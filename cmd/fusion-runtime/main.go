// Command fusion-runtime is the VoiceML webhook service that interprets
// migrated FusionPBX configuration (dialplans, IVRs, call flows, time
// conditions, ring groups, …) and emits TwiML per call.
//
// Routes (all POST, application/x-www-form-urlencoded like Twilio webhooks):
//
//	/domain/{uuid}/voice   — initial VoiceUrl; transfer re-entry (?transfer_to=);
//	                         call-flow PIN callback (?call_flow_pin=<uuid>)
//	/domain/{uuid}/ivr     — <Gather> callback carrying Digits (?menu=<uuid>)
//	/domain/{uuid}/hangup  — call ended; drops per-call session state
//	/healthz               — liveness
package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"strings"

	"fusionpbx-migration/internal/model"
	"fusionpbx-migration/internal/runtime"
)

func main() {
	addr := flag.String("addr", ":8090", "listen address")
	config := flag.String("config", "", "path to runtime.json (migrated configuration)")
	baseURL := flag.String("base-url", "", "public base URL of this runtime (for Gather/transfer callbacks)")
	flag.Parse()

	if *config == "" {
		log.Fatal("fusion-runtime: --config is required")
	}

	cfg, err := model.Load(*config)
	if err != nil {
		log.Fatalf("fusion-runtime: %v", err)
	}
	in := runtime.New(cfg)
	in.BaseURL = *baseURL

	srv := &server{in: in, cfg: cfg}

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc("/domain/", srv.handleDomain)

	log.Printf("fusion-runtime listening on %s (config %s, %d domains, %d dialplans)",
		*addr, *config, len(cfg.Domains), len(cfg.Dialplans))
	log.Fatal(http.ListenAndServe(*addr, mux))
}

type server struct {
	in  *runtime.Interpreter
	cfg *model.Config
}

// handleDomain routes /domain/{uuid}/{voice|ivr|hangup}.
func (s *server) handleDomain(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/domain/")
	domainUUID, endpoint, _ := strings.Cut(rest, "/")
	if domainUUID == "" || endpoint == "" {
		http.Error(w, "want /domain/{uuid}/{voice|ivr|hangup}", http.StatusBadRequest)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form: "+err.Error(), http.StatusBadRequest)
		return
	}

	call := s.buildCall(domainUUID, r)

	var out []byte
	switch endpoint {
	case "voice":
		// A PIN-protected call-flow feature code gathers digits and
		// re-enters here with ?call_flow_pin=<uuid> (RunCallFlowPIN).
		if flow := r.URL.Query().Get("call_flow_pin"); flow != "" {
			out = s.in.RunCallFlowPIN(call, flow, r.Form.Get("Digits"))
			break
		}
		out = s.in.RunVoice(call, r.Form.Get("transfer_to"))
	case "ivr":
		out = s.in.RunIVRDigits(call, r.URL.Query().Get("menu"), r.Form.Get("Digits"))
	case "hangup":
		s.in.DropSession(call.CallSid)
		w.WriteHeader(http.StatusNoContent)
		return
	default:
		http.Error(w, "unknown endpoint "+endpoint, http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	_, _ = w.Write(out)
}

// buildCall resolves the webhook form into a runtime.Call, filling the domain
// name and default context from the IR.
func (s *server) buildCall(domainUUID string, r *http.Request) *runtime.Call {
	f := r.Form
	c := &runtime.Call{
		CallSid:           f.Get("CallSid"),
		DomainUUID:        domainUUID,
		Context:           "public",
		DestinationNumber: strings.TrimPrefix(f.Get("To"), "+"),
		CallerIDNumber:    strings.TrimPrefix(f.Get("From"), "+"),
		CallerIDName:      f.Get("CallerName"),
		To:                f.Get("To"),
		From:              f.Get("From"),
	}
	for i := range s.cfg.Domains {
		if s.cfg.Domains[i].UUID == domainUUID {
			c.DomainName = s.cfg.Domains[i].Name
			break
		}
	}
	if c.DestinationNumber == "" {
		c.DestinationNumber = c.To
	}
	// A transfer re-entry carries ?context=<dialplan context> in the redirect
	// URL; ParseForm merges query values into r.Form, so it wins over the
	// inbound default.
	if ctx := f.Get("context"); ctx != "" {
		c.Context = ctx
	}
	return c
}
