package main

import (
	"crypto/hmac"
	"crypto/sha1" // #nosec G505 -- Twilio's webhook signature is HMAC-SHA1, as in main.go
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"fusionpbx-migration/internal/model"
	"fusionpbx-migration/internal/runtime"
	"fusionpbx-migration/internal/verify"
)

// Every shipped reference scenario must produce the same TwiML through the
// real HTTP webhook handler (with X-Twilio-Signature verified) as through
// verify's direct interpreter calls — the harness cannot pin a Call shape
// the HTTP server never builds (#46's full-suite version).
func TestReferenceSuiteMatchesRealHTTPServer(t *testing.T) {
	const apiKey = "reference-http-test-key"

	// Run verify on an enriched copy of the suite with a VoiceML SIP domain
	// distinct from the FusionPBX domain name, as map --execute writes it.
	// An unenriched IR makes verify apply its documented PlacedBy fallback
	// for caller_extension, which a production HTTP server never needs.
	cfg, err := model.Load("../../scenarios/reference/ir.json")
	if err != nil {
		t.Fatal(err)
	}
	sipNames := map[string]string{}
	if cfg.Provisioned.SIPDomains == nil {
		cfg.Provisioned.SIPDomains = map[string]string{}
	}
	for i, d := range cfg.Domains {
		host := fmt.Sprintf("site%d.vml.voice.tel", i+1)
		cfg.Provisioned.SIPDomains[d.Name] = host
		sipNames[d.Name] = host
	}

	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "cases"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := model.Save(filepath.Join(dir, "ir.json"), cfg); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob("../../scenarios/reference/cases/*.json")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(files)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "cases", filepath.Base(f)), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	vres, err := verify.RunSuite(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	gotByKey := map[string]string{}
	for _, r := range vres.Results {
		if r.Err != "" {
			t.Fatalf("verify scenario %s step %d error: %s", r.Scenario, r.Step, r.Err)
		}
		gotByKey[fmt.Sprintf("%s#%d", r.Scenario, r.Step)] = r.Got
	}

	stepsChecked := 0
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".json")
		raw, err := os.ReadFile(filepath.Join(dir, "cases", filepath.Base(f)))
		if err != nil {
			t.Fatal(err)
		}
		var sc verify.Scenario
		if err := json.Unmarshal(raw, &sc); err != nil {
			t.Fatal(err)
		}

		icfg, err := model.Load(filepath.Join(dir, "ir.json"))
		if err != nil {
			t.Fatal(err)
		}
		in := runtime.New(icfg)
		in.BaseURL = verify.DefaultBaseURL
		in.DefaultLocation = time.UTC
		tn := newTenant(name, in, apiKey)
		srv := &server{tenants: []*tenant{tn}, baseURL: verify.DefaultBaseURL}
		httpSrv := httptest.NewServer(srv.routes())

		base := sc.Call
		if base.CallSid == "" {
			base.CallSid = "verify-" + name
		}
		for i := range sc.Steps {
			st := &sc.Steps[i]
			spec := mergeRefSpec(base, st.Call, name, i+1)
			in.DefaultLocation = time.UTC
			if spec.TimeZone != "" {
				loc, err := time.LoadLocation(spec.TimeZone)
				if err != nil {
					httpSrv.Close()
					t.Fatal(err)
				}
				in.DefaultLocation = loc
			}
			if spec.Now != "" {
				ts, err := time.Parse(time.RFC3339, spec.Now)
				if err != nil {
					httpSrv.Close()
					t.Fatal(err)
				}
				in.Now = func() time.Time { return ts }
			} else {
				in.Now = time.Now
			}

			from, to := spec.CallerIDNumber, spec.Destination
			if from == "" {
				from = "+18029886911"
			}
			if spec.CallerExtension != "" {
				host := in.DomainName(spec.DomainUUID)
				for fusion, sip := range sipNames {
					if strings.EqualFold(fusion, host) {
						host = sip
					}
				}
				from = "sip:" + spec.CallerExtension + "@" + host
				to = "sip:" + spec.Destination + "@" + host
			}
			form := url.Values{}
			for k, v := range map[string]string{
				"CallSid": spec.CallSid, "From": from, "To": to, "CallerName": spec.CallerIDName,
				"Digits": st.Digits, "FinishedOnKey": st.FinishedOnKey, "DialCallStatus": st.DialCallStatus,
				"DialBridged": st.DialBridged, "DialSipResponseCode": st.DialSipResponseCode,
				"ParentCallSid": st.ParentCallSid,
				"RecordingSid":  st.RecordingSid, "RecordingUrl": st.RecordingURL, "RecordingDuration": st.RecordingDuration,
				"TranscriptionText": st.TranscriptionText, "TranscriptionStatus": st.TranscriptionStatus,
				"ReferTransferTarget": st.ReferTransferTarget, "CallStatus": spec.CallStatus,
			} {
				if v != "" {
					form.Set(k, v)
				}
			}
			q := url.Values{}
			for k, v := range st.Query {
				q.Set(k, v)
			}
			publicURL := verify.DefaultBaseURL + "/domain/" + url.PathEscape(spec.DomainUUID) + "/" + st.Endpoint
			if enc := q.Encode(); enc != "" {
				publicURL += "?" + enc
			}

			mac := hmac.New(sha1.New, []byte(apiKey)) // #nosec G401 -- HMAC-SHA1 is the signature scheme
			var params strings.Builder
			keys := make([]string, 0, len(form))
			for k := range form {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				for _, v := range form[k] {
					params.WriteString(k)
					params.WriteString(v)
				}
			}
			mac.Write([]byte(publicURL + params.String()))
			sig := base64.StdEncoding.EncodeToString(mac.Sum(nil))

			u, err := url.Parse(publicURL)
			if err != nil {
				httpSrv.Close()
				t.Fatal(err)
			}
			req, err := http.NewRequest(http.MethodPost, httpSrv.URL+u.RequestURI(), strings.NewReader(form.Encode()))
			if err != nil {
				httpSrv.Close()
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("X-Twilio-Signature", sig)
			resp, err := httpSrv.Client().Do(req)
			if err != nil {
				httpSrv.Close()
				t.Fatal(err)
			}
			rb, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err != nil {
				httpSrv.Close()
				t.Fatal(err)
			}
			stepsChecked++
			want := gotByKey[fmt.Sprintf("%s#%d", name, i+1)]
			if string(rb) != want {
				t.Errorf("%s step %d (%s): HTTP and verify differ:\n  verify: %s\n  http:   %s", name, i+1, st.Endpoint, want, string(rb))
			}
			wantStatus := http.StatusOK
			if st.Endpoint == runtime.EndpointHangup {
				wantStatus = http.StatusNoContent
			}
			if resp.StatusCode != wantStatus {
				t.Errorf("%s step %d (%s): HTTP status %d, want %d", name, i+1, st.Endpoint, resp.StatusCode, wantStatus)
			}
		}
		httpSrv.Close()
	}
	t.Logf("HTTP parity verified on %d steps across %d scenarios", stepsChecked, len(files))
}

func mergeRefSpec(base verify.CallSpec, ov *verify.CallSpec, name string, stepIdx int) verify.CallSpec {
	out := base
	if ov != nil {
		if ov.CallSid != "" {
			out.CallSid = ov.CallSid
		}
		if ov.DomainUUID != "" {
			out.DomainUUID = ov.DomainUUID
		}
		if ov.Context != "" {
			out.Context = ov.Context
		}
		if ov.Destination != "" {
			out.Destination = ov.Destination
		}
		if ov.CallerIDNumber != "" {
			out.CallerIDNumber = ov.CallerIDNumber
		}
		if ov.CallerIDName != "" {
			out.CallerIDName = ov.CallerIDName
		}
		if ov.Now != "" {
			out.Now = ov.Now
		}
		if ov.CallerExtension != "" {
			out.CallerExtension = ov.CallerExtension
		}
		if ov.TimeZone != "" {
			out.TimeZone = ov.TimeZone
		}
		if ov.CallStatus != "" {
			out.CallStatus = ov.CallStatus
		}
	}
	if ov != nil && ov.CallSid == "" {
		out.CallSid = fmt.Sprintf("verify-%s-%d", name, stepIdx)
	}
	return out
}
