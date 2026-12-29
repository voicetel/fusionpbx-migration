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
//	/domain/{uuid}/read       read application <Gather> callback (?seq=)
//	/domain/{uuid}/vm         voicemail retrieval <Gather> callback (*97) (?seq=)
//	/domain/{uuid}/vmtrans    voicemail <Record> transcribeCallback (?seq=)
//	/domain/{uuid}/refer      <Dial referUrl>: a phone transfers the other party (?context=)
//	/domain/{uuid}/confirm    url of a <Dial> target: asks the called party
//	/domain/{uuid}/hangup     status callback: drops per-call state
//	/healthz                  liveness (GET)
//	/readyz                   readiness (GET)
//
// Every /domain request must carry a valid X-Twilio-Signature computed with
// the tenant's API key (VoiceML signs webhooks with it), over --base-url +
// the request path and query. One process may serve several tenants:
// repeat --config (and --auth-token-file, paired by order); each webhook is
// routed by the domain UUID in its path to the tenant whose document holds
// that domain, and verified against that tenant's key. Per-call state and
// live toggles are process-local by default (toggles persist in
// --state-file); --store=postgres moves sessions and toggles into a shared
// PostgreSQL store, so a restart or a second instance keeps calls alive.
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
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"fusionpbx-migration/internal/model"
	"fusionpbx-migration/internal/runtime"
	"fusionpbx-migration/internal/version"
)

// maxBody bounds a webhook body; Twilio-style webhooks are a few KB.
const maxBody = 64 << 10

func main() {
	if err := run(); err != nil {
		log.Fatalf("fusion-runtime: %v", err)
	}
}

type options struct {
	addr                                     string
	configs, authTokenFiles                  configList
	baseURL, stateFile                       string
	storeMode, storeDSN, storeTenant         string
	tlsCert, tlsKey, defaultTZ               string
	maxSessions                              int
	insecureSkipSignature, allowHTTP, logPII bool
	allowCredentials, version                bool
}

// configList collects repeated --config / --auth-token-file flags (one per
// tenant, paired by order).
type configList []string

func (l *configList) String() string { return strings.Join(*l, ", ") }

func (l *configList) Set(v string) error {
	*l = append(*l, v)
	return nil
}

func parseFlags(args []string) (*options, error) {
	fs := flag.NewFlagSet("fusion-runtime", flag.ContinueOnError)
	o := &options{}
	fs.StringVar(&o.addr, "addr", ":8090", "listen address")
	fs.Var(&o.configs, "config", "path to runtime.json (written by fusion-migrate map --execute); repeat to serve several tenants from one process")
	fs.StringVar(&o.baseURL, "base-url", "", "public https base URL of this runtime as VoiceML calls it (required)")
	fs.Var(&o.authTokenFiles, "auth-token-file", "file holding a tenant API key used to verify X-Twilio-Signature (or $FUSION_RUNTIME_AUTH_TOKEN); repeat once per --config, paired by order")
	fs.StringVar(&o.stateFile, "state-file", "", "persist the voicemail index and what users change by phone (call flows, follow-me, forwarding, do not disturb, agent logins, voicemail PINs) here (single tenant; recommended). With --store, an empty store takes over this file once")
	fs.StringVar(&o.storeMode, "store", "", `shared state store: "postgres" keeps sessions and toggles in PostgreSQL (--store-dsn), so a restart or a second instance keeps calls alive`)
	fs.StringVar(&o.storeDSN, "store-dsn", "", "PostgreSQL DSN for --store=postgres (or $FUSION_RUNTIME_STORE_DSN)")
	fs.StringVar(&o.storeTenant, "store-tenant", "", "label isolating co-hosted runtimes sharing one store database (default: fusion-runtime; with several --config files each adds its file name)")
	fs.StringVar(&o.tlsCert, "tls-cert", "", "serve TLS with this certificate (otherwise terminate TLS at a reverse proxy)")
	fs.StringVar(&o.tlsKey, "tls-key", "", "TLS private key")
	fs.StringVar(&o.defaultTZ, "default-tz", "", "IANA zone of the old FreeSWITCH server, such as America/New_York: for date-time and dst conditions, strftime and conference room schedules, and all time conditions of calls whose dialplan sets no timezone (default: the time zone setting of FusionPBX, then the host zone)")
	fs.IntVar(&o.maxSessions, "max-sessions", runtime.DefaultMaxSessions, "live call-session limit")
	fs.BoolVar(&o.insecureSkipSignature, "insecure-skip-signature", false, "accept unsigned webhooks (lab use only)")
	fs.BoolVar(&o.allowHTTP, "allow-insecure-http", false, "permit an http:// --base-url (lab use only)")
	fs.BoolVar(&o.logPII, "log-pii", false, "log phone numbers and caller IDs unmasked")
	fs.BoolVar(&o.allowCredentials, "allow-credentials-in-config", false, "accept a config that still carries passwords (the IR instead of runtime.json)")
	fs.BoolVar(&o.version, "version", false, "print the version and exit")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if fs.NArg() > 0 { // parsing stopped there: the flags after it would be lost
		return nil, fmt.Errorf("unexpected argument %q (write --flag=false to turn a flag off)", fs.Arg(0))
	}
	switch {
	case o.version:
		return o, nil
	case len(o.configs) == 0:
		return nil, errors.New("--config is required")
	case o.baseURL == "":
		return nil, errors.New("--base-url is required: every Gather, Dial and transfer callback is built from it")
	case len(o.configs) > 1 && o.stateFile != "":
		return nil, errors.New("--state-file serves a single tenant; serve several tenants with --store=postgres")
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
	if o.storeMode != "" && o.storeMode != "postgres" {
		return nil, fmt.Errorf("--store %q is not a known store (postgres)", o.storeMode)
	}
	if o.storeMode == "postgres" {
		if o.storeDSN == "" {
			o.storeDSN = strings.TrimSpace(os.Getenv("FUSION_RUNTIME_STORE_DSN"))
		}
		if o.storeDSN == "" {
			return nil, errors.New("--store=postgres needs --store-dsn (or $FUSION_RUNTIME_STORE_DSN)")
		}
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

// readTokenFiles resolves one signature key per tenant: one --auth-token-file
// per --config (paired by order), or $FUSION_RUNTIME_AUTH_TOKEN for a single
// tenant, or empty when signatures are disabled.
func readTokenFiles(o *options) ([]string, error) {
	if o.insecureSkipSignature {
		log.Printf("fusion-runtime: WARNING: webhook signatures are NOT verified (--insecure-skip-signature)")
		return make([]string, len(o.configs)), nil
	}
	if len(o.authTokenFiles) > 0 {
		if len(o.authTokenFiles) != len(o.configs) {
			return nil, fmt.Errorf("got %d --auth-token-file(s) for %d --config(s): repeat --auth-token-file once per --config, paired by order",
				len(o.authTokenFiles), len(o.configs))
		}
		tokens := make([]string, len(o.authTokenFiles))
		for i, path := range o.authTokenFiles {
			var err error
			if tokens[i], err = readTokenFile(path); err != nil {
				return nil, err
			}
		}
		return tokens, nil
	}
	if len(o.configs) == 1 {
		if tok := strings.TrimSpace(os.Getenv("FUSION_RUNTIME_AUTH_TOKEN")); tok != "" {
			return []string{tok}, nil
		}
	}
	return nil, errors.New("webhook signature key missing: pass --auth-token-file per --config, or set $FUSION_RUNTIME_AUTH_TOKEN (the tenant API key)")
}

func readTokenFile(path string) (string, error) {
	raw, err := os.ReadFile(path) // #nosec G304 G703 -- operator-supplied path
	if err != nil {
		return "", fmt.Errorf("reading --auth-token-file: %w", err)
	}
	tok := strings.TrimSpace(string(raw))
	if tok == "" {
		return "", fmt.Errorf("--auth-token-file %s is empty", path)
	}
	return tok, nil
}

// storeTenantLabel derives the store-scoping label for a tenant: the flag
// value for a single tenant, flag+"."+config-stem for several sharing one
// database. Deterministic across restarts, distinct per document.
func storeTenantLabel(o *options, configPath string) string {
	base := strings.TrimSuffix(filepath.Base(configPath), filepath.Ext(configPath))
	base = regexp.MustCompile(`[^A-Za-z0-9._-]+`).ReplaceAllString(base, "_")
	if len(o.configs) == 1 && o.storeTenant != "" {
		return o.storeTenant
	}
	label := o.storeTenant
	if label == "" {
		label = "fusion-runtime"
	}
	if len(o.configs) > 1 {
		label = label + "." + base
	}
	return label
}

// storeLabels derives the shared-store scope label for every --config. With
// --store=postgres two tenants must never resolve to the same label, or their
// sessions, toggles and voicemail index would silently share rows.
func storeLabels(o *options, storeDSN string) ([]string, error) {
	labels := make([]string, len(o.configs))
	seen := map[string]int{}
	for i, path := range o.configs {
		label := storeTenantLabel(o, path)
		labels[i] = label
		if storeDSN == "" {
			continue
		}
		if prev, dup := seen[label]; dup {
			return nil, fmt.Errorf("--config files %s and %s derive the same store tenant label %q; rename one file so each tenant has its own store scope, or serve them in separate processes with --store-tenant",
				o.configs[prev], path, label)
		}
		seen[label] = i
	}
	return labels, nil
}

// tenant is one served runtime document with its own signature key.
type tenant struct {
	label string // log identity; also the shared-store scope
	in    *runtime.Interpreter
	// token is the API key verifying this tenant's webhooks ("" = not
	// verified). SIGHUP replaces it while requests are served.
	token atomic.Pointer[string]
}

func newTenant(label string, in *runtime.Interpreter, token string) *tenant {
	t := &tenant{label: label, in: in}
	t.token.Store(&token)
	return t
}

// domainTaken reports a domain of cfg that another tenant serves already.
// Webhooks are routed by domain, so that only one tenant would get them. self
// is the tenant that cfg is for, -1 for a new one; paths are the tenants'
// config files.
func domainTaken(cfg *model.Config, tenants []*tenant, self int, paths []string) error {
	for i, tn := range tenants {
		if i == self {
			continue
		}
		for _, d := range cfg.Domains {
			if tn.in.HasDomain(d.UUID) {
				return fmt.Errorf("domain %s (%s) is also in %s: a domain can be served for one tenant only; build one document for each with fusion-migrate model --domain", d.Name, d.UUID, paths[i])
			}
		}
	}
	return nil
}

// reload reads every config and signature key again. What cannot be read
// stays as it is; live calls keep their state.
func reload(o *options, tenants []*tenant) {
	for i, path := range o.configs {
		if !o.insecureSkipSignature && i < len(o.authTokenFiles) {
			if token, err := readTokenFile(o.authTokenFiles[i]); err != nil {
				log.Printf("fusion-runtime: keeping the current signature key: %v", logSafe(err.Error())) // #nosec G706 -- CR/LF-escaped via logSafe
			} else {
				tenants[i].token.Store(&token)
			}
		}
		next, err := loadConfig(path, o.allowCredentials)
		if err == nil {
			err = domainTaken(next, tenants, i, o.configs)
		}
		if err != nil {
			log.Printf("fusion-runtime: reload refused for %s, keeping the current config: %v", logSafe(path), logSafe(err.Error())) // #nosec G706 -- flag-derived path, CR/LF-escaped via logSafe
			continue
		}
		tenants[i].in.Reload(next)
		log.Printf("fusion-runtime: config %s reloaded (%d domains, %d dialplans)", logSafe(path), len(next.Domains), len(next.Dialplans)) // #nosec G706 -- flag-derived path, CR/LF-escaped via logSafe
		warnServerZone(path, o.defaultTZ, next)
	}
}

// warnServerZone tells the operator which time conditions and rooms need the old
// FreeSWITCH server's zone, which --default-tz supplies.
func warnServerZone(path, defaultTZ string, cfg *model.Config) {
	if defaultTZ != "" {
		return
	}
	if names := runtime.ServerZoneDialplans(cfg); len(names) > 0 {
		log.Printf("fusion-runtime: WARNING: %s has time conditions in dialplan(s) %s that FreeSWITCH reads in its server's time zone (date-time, dst and strftime, or no dialplan sets timezone); without --default-tz the runtime uses each call's zone or the time zone setting, which is UTC unless changed (pass --default-tz <IANA zone of the FusionPBX server, such as America/New_York, from timedatectl on it>)", // #nosec G706 -- values are CR/LF-escaped via logSafe
			logSafe(path), logSafe(strings.Join(names, ", ")))
	}
	if names := runtime.ServerZoneConferences(cfg); len(names) > 0 {
		log.Printf("fusion-runtime: WARNING: %s has conference rooms with a start or stop time in %s, which FusionPBX reads in its server's time zone; pass that zone with --default-tz, or the rooms can open and close at the wrong hour", // #nosec G706 -- values are CR/LF-escaped via logSafe
			logSafe(path), logSafe(strings.Join(names, ", ")))
	}
}

// buildTenants loads every --config into its own interpreter. storeDSN is
// empty unless --store=postgres: then each tenant gets its own scoped store
// (the label keeps tenants' sessions and toggles apart in one database).
func buildTenants(o *options, tokens []string, storeDSN string) (tenants []*tenant, closers []interface{ Close() error }, err error) {
	labels, err := storeLabels(o, storeDSN)
	if err != nil {
		return nil, nil, err
	}
	tenants = make([]*tenant, 0, len(o.configs))
	for i, path := range o.configs {
		cfg, err := loadConfig(path, o.allowCredentials)
		if err != nil {
			return nil, nil, err
		}
		if err := domainTaken(cfg, tenants, -1, o.configs); err != nil {
			return nil, nil, fmt.Errorf("--config %s: %w", path, err)
		}
		in := runtime.New(cfg)
		in.BaseURL = o.baseURL
		in.SetMaxSessions(o.maxSessions)
		if o.defaultTZ != "" {
			loc, err := time.LoadLocation(o.defaultTZ)
			if err != nil {
				return nil, nil, fmt.Errorf("--default-tz: %w", err)
			}
			in.ServerLocation = loc
		}
		warnServerZone(path, o.defaultTZ, cfg)
		label := labels[i]
		switch {
		case storeDSN != "":
			// The store lives as long as the process: closed on shutdown in
			// run(), not here (a defer in this helper would close it as soon
			// as the first tenant finished building).
			tenStore, err := runtime.NewPostgresStore(context.Background(), storeDSN, label)
			if err != nil {
				return nil, nil, err
			}
			closers = append(closers, tenStore)
			if o.stateFile != "" { // a store without state takes it over
				if err := in.UseStateFile(o.stateFile); err != nil {
					return nil, nil, err
				}
			}
			if err := in.UseStore(tenStore); err != nil {
				return nil, nil, err
			}
		case o.stateFile != "":
			if err := in.UseStateFile(o.stateFile); err != nil {
				return nil, nil, err
			}
		default:
			log.Printf("fusion-runtime: WARNING: no --state-file and no --store; a restart forgets new voicemail messages and all that users changed by phone (call flows, follow-me, forwarding, PINs)")
		}
		tenants = append(tenants, newTenant(label, in, tokens[i]))
	}
	return tenants, closers, nil
}

func run() error {
	o, err := parseFlags(os.Args[1:])
	if err != nil {
		return err
	}
	if o.version {
		fmt.Println("fusion-runtime", version.String())
		return nil
	}
	log.Printf("fusion-runtime: version %s", version.String())
	tokens, err := readTokenFiles(o)
	if err != nil {
		return err
	}
	if !o.logPII {
		runtime.Logf = maskedLogf
	}
	var cert *certificate // nil: a reverse proxy terminates TLS
	if o.tlsCert != "" {
		if cert, err = newCertificate(o.tlsCert, o.tlsKey); err != nil {
			return err
		}
	}
	tenants, stores, err := buildTenants(o, tokens, o.storeDSN)
	if err != nil {
		return err
	}
	defer func() {
		for _, st := range stores {
			_ = st.Close()
		}
	}()

	srv := &server{tenants: tenants, baseURL: strings.TrimRight(o.baseURL, "/"), logPII: o.logPII}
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

	if cert != nil {
		httpSrv.TLSConfig = cert.config()
		go cert.watch(ctx)
	}

	// SIGHUP: reload every config, signature key and the TLS certificate.
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	go func() {
		for range hup {
			reload(o, tenants)
			if cert != nil {
				cert.refresh()
			}
		}
	}()

	startLamps(ctx, o, tenants)

	// Evict idle per-call sessions (memory and the shared store).
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				live := 0
				swept := 0
				for _, tn := range tenants {
					swept += tn.in.SweepSessions()
					live += tn.in.LiveSessions()
				}
				if swept > 0 {
					log.Printf("fusion-runtime: swept %d idle session(s); %d live", swept, live) // #nosec G706 -- counts only
				}
			}
		}
	}()

	errc := make(chan error, 1)
	go func() {
		log.Printf("fusion-runtime listening on %s (%d tenant(s), base %s)",
			logSafe(o.addr), len(tenants), logSafe(o.baseURL)) // #nosec G706 -- flag-derived values, CR/LF-escaped via logSafe
		if cert != nil {
			errc <- httpSrv.ListenAndServeTLS("", "") // from TLSConfig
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
	tenants []*tenant
	baseURL string
	logPII  bool
	ready   atomic.Bool
}

// forDomain routes a webhook to the tenant whose document holds the domain
// UUID in its path. nil = unknown domain.
func (s *server) forDomain(domainUUID string) *tenant {
	for _, t := range s.tenants {
		if t.in.HasDomain(domainUUID) {
			return t
		}
	}
	return nil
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
	runtime.EndpointPIN: true, runtime.EndpointConfPIN: true, runtime.EndpointPINNumber: true, runtime.EndpointRead: true,
	runtime.EndpointVM: true, runtime.EndpointVMTrans: true, runtime.EndpointRefer: true,
	runtime.EndpointConfirm: true, runtime.EndpointHangup: true,
}

// logSafe escapes CR/LF so request- and flag-derived values cannot forge
// log lines (gosec G706).
var logEscaper = strings.NewReplacer("\n", "\\n", "\r", "\\r")

func logSafe(s string) string { return logEscaper.Replace(s) }

// handleDomain serves /domain/{uuid}/{endpoint}, routed to the tenant whose
// document holds the domain UUID.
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

	tn := s.forDomain(domainUUID)
	if tn == nil {
		fail(http.StatusNotFound, "unknown domain")
		return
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
	if !tn.validSignature(s.baseURL, r) {
		fail(http.StatusForbidden, "invalid or missing X-Twilio-Signature")
		return
	}
	callSid = r.PostForm.Get("CallSid")

	if endpoint == runtime.EndpointHangup {
		// Status callbacks fire for intermediate states too; only a final
		// state ends the call.
		switch r.PostForm.Get("CallStatus") {
		case "", "completed", "busy", "failed", "no-answer", "canceled":
			tn.in.DropSession(callSid)
		}
		status = http.StatusNoContent
		w.WriteHeader(status)
		return
	}

	out, err := tn.in.Handle(tn.in.Webhook(domainUUID, endpoint, r.URL.Query(), r.PostForm))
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

// validSignature checks X-Twilio-Signature with THIS tenant's API key:
// base64(HMAC-SHA1(key, URL + for POST each form parameter name+value,
// sorted by name)). The URL is the public URL VoiceML called: --base-url's
// origin (and path prefix) plus the request path and query.
func (t *tenant) validSignature(baseURL string, r *http.Request) bool {
	token := *t.token.Load()
	if token == "" {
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
		// Of a repeated parameter VoiceML signs the first value, the one that
		// Get reads.
		params.WriteString(k)
		params.WriteString(r.PostForm.Get(k))
	}
	for _, candidate := range t.signedURLs(baseURL, r) {
		mac := hmac.New(sha1.New, []byte(token))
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
func (t *tenant) signedURLs(baseURL string, r *http.Request) []string {
	u, _ := url.Parse(baseURL)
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
	log.Printf("[fusion-runtime] %s", logSafe(msg)) // #nosec G706 -- CR/LF-escaped via logSafe
}
