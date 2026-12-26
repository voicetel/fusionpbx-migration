// Command fusion-runtime is the VoiceML webhook service that interprets
// migrated FusionPBX configuration (dialplans, IVRs, call flows, time
// conditions, ring groups, …) and emits TwiML per call.
//
// Routes (POST, application/x-www-form-urlencoded like Twilio webhooks):
//
//	/domain/{uuid}/voice      initial VoiceUrl; transfer re-entry (?transfer_to=&context=)
//	/domain/{uuid}/ivr        IVR <Gather> callback (?menu=&seq=)
//	/domain/{uuid}/dial       <Dial>/<Record> action callback (?seq=)
//	/domain/{uuid}/pin        call-flow PIN <Gather> callback (?call_flow_pin=&seq=)
//	/domain/{uuid}/confpin    conference-center PIN <Gather> callback (?center=&seq=)
//	/domain/{uuid}/pinnumber  pin_number.lua <Gather> callback (?seq=)
//	/domain/{uuid}/vm         voicemail retrieval <Gather> callback (*97) (?seq=)
//	/domain/{uuid}/vmtrans    voicemail <Record> transcribeCallback (?seq=)
//	/domain/{uuid}/hangup     status callback: drops per-call state
//	/healthz                  liveness (GET)
//	/readyz                   readiness (GET)
//
// Every /domain request must carry a valid X-Twilio-Signature computed with
// the tenant's API key (VoiceML signs webhooks with it), over --base-url +
// the request path and query. Run one instance per tenant: per-call state
// and live toggles are process-local (toggles persist in --state-file).
package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha1" // #nosec G505 -- Twilio's webhook signature is HMAC-SHA1
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"fusionpbx-migration/internal/model"
	"fusionpbx-migration/internal/runtime"
)

// maxBody bounds a webhook body; Twilio-style webhooks are a few KB.
const maxBody = 64 << 10

func main() {
	if err := run(); err != nil {
		log.Fatalf("fusion-runtime: %v", err)
	}
}

type options struct {
	addr, config, baseURL, authTokenFile, stateFile string
	tlsCert, tlsKey, defaultTZ                      string
	maxSessions                                     int
	insecureSkipSignature, allowHTTP, logPII        bool
	allowCredentials                                bool
}

func parseFlags(args []string) (*options, error) {
	fs := flag.NewFlagSet("fusion-runtime", flag.ContinueOnError)
	o := &options{}
	fs.StringVar(&o.addr, "addr", ":8090", "listen address")
	fs.StringVar(&o.config, "config", "", "path to runtime.json (written by fusion-migrate map --execute)")
	fs.StringVar(&o.baseURL, "base-url", "", "public https base URL of this runtime as VoiceML calls it (required)")
	fs.StringVar(&o.authTokenFile, "auth-token-file", "", "file holding the tenant API key used to verify X-Twilio-Signature (or $FUSION_RUNTIME_AUTH_TOKEN)")
	fs.StringVar(&o.stateFile, "state-file", "", "persist call-flow / follow-me toggles here (recommended)")
	fs.StringVar(&o.tlsCert, "tls-cert", "", "serve TLS with this certificate (otherwise terminate TLS at a reverse proxy)")
	fs.StringVar(&o.tlsKey, "tls-key", "", "TLS private key")
	fs.StringVar(&o.defaultTZ, "default-tz", "", "IANA zone for time conditions when the domain sets none (default: host zone)")
	fs.IntVar(&o.maxSessions, "max-sessions", runtime.DefaultMaxSessions, "live call-session limit")
	fs.BoolVar(&o.insecureSkipSignature, "insecure-skip-signature", false, "accept unsigned webhooks (lab use only)")
	fs.BoolVar(&o.allowHTTP, "allow-insecure-http", false, "permit an http:// --base-url (lab use only)")
	fs.BoolVar(&o.logPII, "log-pii", false, "log phone numbers and caller IDs unmasked")
	fs.BoolVar(&o.allowCredentials, "allow-credentials-in-config", false, "accept a config that still carries passwords (the IR instead of runtime.json)")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	switch {
	case o.config == "":
		return nil, errors.New("--config is required")
	case o.baseURL == "":
		return nil, errors.New("--base-url is required: every Gather, Dial and transfer callback is built from it")
	}
	u, err := url.Parse(o.baseURL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, fmt.Errorf("--base-url %q is not an absolute http(s) URL", o.baseURL)
	}
	if u.Scheme == "http" && !o.allowHTTP {
		return nil, errors.New("--base-url must be https (webhooks carry caller data and PINs); --allow-insecure-http overrides for lab use")
	}
	if (o.tlsCert == "") != (o.tlsKey == "") {
		return nil, errors.New("--tls-cert and --tls-key go together")
	}
	return o, nil
}

func loadConfig(path string, allowCredentials bool) (*model.Config, error) {
	cfg, err := model.Load(path)
	if err != nil {
		return nil, err
	}
	if model.HasSecrets(cfg) && !allowCredentials {
		return nil, fmt.Errorf("%s still carries SIP, gateway or device passwords, or settings that hold one; serve the runtime.json written by "+
			"fusion-migrate map --execute (or pass --allow-credentials-in-config)", path)
	}
	if len(cfg.Domains) == 0 {
		return nil, fmt.Errorf("%s has no domains", path)
	}
	return cfg, nil
}

func readToken(o *options) (string, error) {
	if o.insecureSkipSignature {
		log.Printf("fusion-runtime: WARNING: webhook signatures are NOT verified (--insecure-skip-signature)")
		return "", nil
	}
	if o.authTokenFile != "" {
		raw, err := os.ReadFile(o.authTokenFile) // #nosec G304 G703 -- operator-supplied path
		if err != nil {
			return "", fmt.Errorf("reading --auth-token-file: %w", err)
		}
		if tok := strings.TrimSpace(string(raw)); tok != "" {
			return tok, nil
		}
		return "", fmt.Errorf("--auth-token-file %s is empty", o.authTokenFile)
	}
	if tok := strings.TrimSpace(os.Getenv("FUSION_RUNTIME_AUTH_TOKEN")); tok != "" {
		return tok, nil
	}
	return "", errors.New("webhook signature key missing: pass --auth-token-file or set $FUSION_RUNTIME_AUTH_TOKEN (the tenant API key)")
}

func run() error {
	o, err := parseFlags(os.Args[1:])
	if err != nil {
		return err
	}
	token, err := readToken(o)
	if err != nil {
		return err
	}
	cfg, err := loadConfig(o.config, o.allowCredentials)
	if err != nil {
		return err
	}
	if !o.logPII {
		runtime.Logf = maskedLogf
	}

	in := runtime.New(cfg)
	in.BaseURL = o.baseURL
	in.SetMaxSessions(o.maxSessions)
	if o.defaultTZ != "" {
		loc, err := time.LoadLocation(o.defaultTZ)
		if err != nil {
			return fmt.Errorf("--default-tz: %w", err)
		}
		in.DefaultLocation = loc
	}
	if o.stateFile != "" {
		if err := in.UseStateFile(o.stateFile); err != nil {
			return err
		}
	} else {
		log.Printf("fusion-runtime: WARNING: no --state-file; call-flow and follow-me toggles reset on restart")
	}

	srv := &server{in: in, token: token, baseURL: strings.TrimRight(o.baseURL, "/"), logPII: o.logPII}
	srv.ready.Store(true)
	httpSrv := &http.Server{
		Addr:              o.addr,
		Handler:           srv.routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       90 * time.Second,
		MaxHeaderBytes:    32 << 10,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// SIGHUP: reload the config atomically (live calls keep their state).
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	go func() {
		for range hup {
			next, err := loadConfig(o.config, o.allowCredentials)
			if err != nil {
				log.Printf("fusion-runtime: reload refused, keeping the current config: %v", err)
				continue
			}
			in.Reload(next)
			log.Printf("fusion-runtime: config reloaded (%d domains, %d dialplans)", len(next.Domains), len(next.Dialplans))
		}
	}()

	// Evict idle per-call sessions.
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if n := in.SweepSessions(); n > 0 {
					log.Printf("fusion-runtime: swept %d idle session(s); %d live", n, in.LiveSessions())
				}
			}
		}
	}()

	errc := make(chan error, 1)
	go func() {
		log.Printf("fusion-runtime listening on %s (config %s, %d domains, %d dialplans, base %s)", // #nosec G706 -- flag-derived values, CR/LF-escaped via logSafe
			logSafe(o.addr), logSafe(o.config), len(cfg.Domains), len(cfg.Dialplans), logSafe(o.baseURL))
		if o.tlsCert != "" {
			errc <- httpSrv.ListenAndServeTLS(o.tlsCert, o.tlsKey)
			return
		}
		errc <- httpSrv.ListenAndServe()
	}()

	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-ctx.Done():
	}
	log.Printf("fusion-runtime: shutting down")
	srv.ready.Store(false)
	shutCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return httpSrv.Shutdown(shutCtx)
}

type server struct {
	in      *runtime.Interpreter
	token   string // tenant API key; "" = signatures not verified
	baseURL string
	logPII  bool
	ready   atomic.Bool
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !s.ready.Load() {
			http.Error(w, "shutting down", http.StatusServiceUnavailable)
			return
		}
		_, _ = fmt.Fprintln(w, "ready")
	})
	mux.HandleFunc("POST /domain/{uuid}/{endpoint}", s.handleDomain)
	return mux
}

var endpoints = map[string]bool{
	runtime.EndpointVoice: true, runtime.EndpointIVR: true, runtime.EndpointDial: true,
	runtime.EndpointPIN: true, runtime.EndpointConfPIN: true, runtime.EndpointPINNumber: true,
	runtime.EndpointVM: true, runtime.EndpointVMTrans: true, runtime.EndpointHangup: true,
}

// logSafe escapes CR/LF so request- and flag-derived values cannot forge
// log lines (gosec G706).
var logEscaper = strings.NewReplacer("\n", "\\n", "\r", "\\r")

func logSafe(s string) string { return logEscaper.Replace(s) }

// handleDomain serves /domain/{uuid}/{endpoint}.
func (s *server) handleDomain(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	domainUUID, endpoint := r.PathValue("uuid"), r.PathValue("endpoint")
	status := http.StatusOK
	callSid := ""
	defer func() {
		log.Printf("%s %s → %d (%s, CallSid %s)", // #nosec G706 -- request-derived values are CR/LF-escaped via logSafe
			logSafe(r.Method), logSafe(r.URL.Path), status, time.Since(start).Round(time.Millisecond), logSafe(callSid))
	}()
	fail := func(code int, msg string) {
		status = code
		http.Error(w, msg, code)
	}

	if !endpoints[endpoint] {
		fail(http.StatusNotFound, "unknown endpoint")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if err := r.ParseForm(); err != nil {
		fail(http.StatusBadRequest, "bad form")
		return
	}
	if !s.validSignature(r) {
		fail(http.StatusForbidden, "invalid or missing X-Twilio-Signature")
		return
	}
	callSid = r.PostForm.Get("CallSid")

	if endpoint == runtime.EndpointHangup {
		// Status callbacks fire for intermediate states too; only a final
		// state ends the call.
		switch r.PostForm.Get("CallStatus") {
		case "", "completed", "busy", "failed", "no-answer", "canceled":
			s.in.DropSession(callSid)
		}
		status = http.StatusNoContent
		w.WriteHeader(status)
		return
	}

	call := s.buildCall(domainUUID, r)
	out, err := s.in.Handle(runtime.Request{
		Endpoint:            endpoint,
		Call:                call,
		Query:               r.URL.Query(),
		Digits:              r.PostForm.Get("Digits"),
		DialCallStatus:      r.PostForm.Get("DialCallStatus"),
		RecordingSid:        r.PostForm.Get("RecordingSid"),
		RecordingURL:        r.PostForm.Get("RecordingUrl"),
		RecordingDuration:   r.PostForm.Get("RecordingDuration"),
		TranscriptionText:   r.PostForm.Get("TranscriptionText"),
		TranscriptionStatus: r.PostForm.Get("TranscriptionStatus"),
	})
	switch {
	case errors.Is(err, runtime.ErrUnknownDomain):
		fail(http.StatusNotFound, "unknown domain")
		return
	case errors.Is(err, runtime.ErrMissingCallSid):
		fail(http.StatusBadRequest, "missing CallSid")
		return
	case errors.Is(err, runtime.ErrTooManySessions):
		w.Header().Set("Retry-After", "5")
		fail(http.StatusServiceUnavailable, "session limit reached")
		return
	case err != nil:
		log.Printf("fusion-runtime: %s: %v", logSafe(endpoint), logSafe(err.Error())) // #nosec G706 -- endpoint is validated against a fixed set; err is CR/LF-escaped
		fail(http.StatusInternalServerError, "internal error")
		return
	}
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(out) // #nosec G705 -- TwiML is rendered with XML escaping
}

// buildCall resolves the webhook form into a runtime.Call. A call from one
// of the domain's VoiceML SIP devices (From sip:<ext>@<its SIP domain>) is
// an internal call: it runs in the extension's user context with the
// extension's directory variables, as FreeSWITCH would after
// authentication. Every other call is an inbound call in the public context.
func (s *server) buildCall(domainUUID string, r *http.Request) *runtime.Call {
	f := r.PostForm
	from, to := f.Get("From"), f.Get("To")
	c := &runtime.Call{
		CallSid:           f.Get("CallSid"),
		DomainUUID:        domainUUID,
		DomainName:        s.in.DomainName(domainUUID),
		Context:           "public",
		DestinationNumber: strings.TrimPrefix(to, "+"),
		CallerIDNumber:    strings.TrimPrefix(from, "+"),
		CallerIDName:      f.Get("CallerName"),
		To:                to,
		From:              from,
	}
	if x, dialed, ok := s.in.ResolveSIPCaller(domainUUID, from, to); ok {
		c.Caller = x
		c.CallerIDNumber = x.Extension
		c.DestinationNumber = dialed
		c.Context = x.UserContext
		if c.Context == "" {
			c.Context = c.DomainName
		}
	}
	return c
}

// validSignature checks X-Twilio-Signature: base64(HMAC-SHA1(key, URL +
// for POST each form parameter name+value, sorted by name)). The URL is the
// public URL VoiceML called: --base-url's origin (and path prefix) plus the
// request path and query.
func (s *server) validSignature(r *http.Request) bool {
	if s.token == "" {
		return true
	}
	got := r.Header.Get("X-Twilio-Signature")
	if got == "" {
		return false
	}
	var params strings.Builder
	keys := make([]string, 0, len(r.PostForm))
	for k := range r.PostForm {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		for _, v := range r.PostForm[k] {
			params.WriteString(k)
			params.WriteString(v)
		}
	}
	for _, candidate := range s.signedURLs(r) {
		mac := hmac.New(sha1.New, []byte(s.token))
		mac.Write([]byte(candidate + params.String()))
		want := base64.StdEncoding.EncodeToString(mac.Sum(nil))
		if subtle.ConstantTimeCompare([]byte(want), []byte(got)) == 1 {
			return true
		}
	}
	return false
}

// signedURLs lists the URL forms VoiceML may have signed: the base URL with
// its path prefix (runtime mounted under a prefix the proxy strips) and the
// bare origin.
func (s *server) signedURLs(r *http.Request) []string {
	u, _ := url.Parse(s.baseURL)
	origin := u.Scheme + "://" + u.Host
	reqURI := r.URL.RequestURI()
	out := []string{origin + reqURI}
	if p := strings.TrimRight(u.Path, "/"); p != "" && !strings.HasPrefix(reqURI, p+"/") {
		out = append(out, origin+p+reqURI)
	}
	return out
}

// phoneLike matches runs of 7+ digits (optionally +-prefixed): phone
// numbers and PINs in runtime notes.
var phoneLike = regexp.MustCompile(`\+?\d{7,}`)

// maskedLogf logs runtime notes with phone-number-like digit runs masked to
// their last 4 digits.
func maskedLogf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	msg = phoneLike.ReplaceAllStringFunc(msg, func(m string) string {
		return strings.Repeat("•", len(m)-4) + m[len(m)-4:]
	})
	log.Printf("[fusion-runtime] %s", msg)
}
