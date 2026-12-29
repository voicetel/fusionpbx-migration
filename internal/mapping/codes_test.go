package mapping

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"fusionpbx-migration/internal/model"
)

// codeServer mints and revokes provision codes.
type codeServer struct {
	status  int // answer with this error when set
	minted  []string
	revoked []string
	domains []string
}

func (c *codeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	path := strings.TrimPrefix(r.URL.Path, acct)
	switch {
	case c.status != 0:
		w.WriteHeader(c.status)
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 20500, "message": "device provisioning is not enabled"})
	case r.Method == "DELETE":
		c.revoked = append(c.revoked, path)
		w.WriteHeader(http.StatusNoContent)
	default:
		c.minted = append(c.minted, path)
		c.domains = append(c.domains, r.PostForm.Get("Domain"))
		n := len(c.minted)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"sid": fmt.Sprintf("PG%d", n), "code": fmt.Sprintf("AAAA-%04d", n),
			"expires_at": codeNow.AddDate(0, 0, 30).Format(time.RFC3339)})
	}
}

var codeNow = time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

func codeConfig() *model.Config {
	ext := func(uuid, name string) model.Extension {
		return model.Extension{UUID: uuid, DomainUUID: "d", Extension: name, Password: "Secret-Pass-1", Enabled: true, EffectiveCIDName: "Name " + name}
	}
	return &model.Config{
		Domains:    []model.Domain{{UUID: "d", Name: "pbx.example.com"}},
		Extensions: []model.Extension{ext("b", "1002"), ext("a", "1001"), ext("dash", "1003-desk"), ext("new", "1004")},
		Voicemails: []model.Voicemail{{DomainUUID: "d", Extension: "1001", MailTo: "a@example.com"}},
	}
}

func codeState() *State {
	return &State{Created: map[string]Created{
		"sip_domain:d":      {Sid: "SD1", Name: "site.vml.voice.tel"},
		"credential_list:d": {Sid: "CL1"},
		"credential:a":      {Sid: "CRa"},
		"credential:b":      {Sid: "CRb"},
		"credential:dash":   {Sid: "CRdash"},
	}}
}

func mint(t *testing.T, srv *codeServer, state *State, o CodeOptions) (map[string]string, error) {
	t.Helper()
	hs := newPlatform(srv)
	defer hs.Close()
	if o.Now == nil {
		o.Now = func() time.Time { return codeNow }
	}
	res, err := executor(hs.URL, state).MintCodes(codeConfig(), o)
	got := map[string]string{}
	for _, r := range res {
		got[r.ExtensionUUID] = r.Status
	}
	return got, err
}

func TestMintCodes(t *testing.T) {
	srv, state := &codeServer{}, codeState()
	got, err := mint(t, srv, state, CodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// 1003-desk cannot sign in to an app; 1004 was never mapped.
	want := map[string]string{"a": "minted", "b": "minted", "dash": "skipped", "new": "skipped"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("results = %v, want %v", got, want)
	}
	if srv.minted[1] != "/SIP/CredentialLists/CL1/Credentials/CRa/ProvisionCodes" || srv.domains[1] != "site.vml.voice.tel" {
		t.Errorf("requests = %v %v", srv.minted, srv.domains)
	}

	list := state.Handovers(codeConfig(), codeNow)
	if len(list) != 2 || list[0].Extension != "1001" || list[0].Email != "a@example.com" || list[0].Code != "AAAA-0002" || list[0].Name != "Name 1001" {
		t.Errorf("handovers = %+v", list)
	}

	// Again: nothing to do.
	if got, _ = mint(t, srv, state, CodeOptions{}); got["a"] != "valid" || len(srv.minted) != 2 {
		t.Errorf("re-run = %v, %d minted", got, len(srv.minted))
	}
	// A replaced credential invalidates its code.
	state.Created["credential:b"] = Created{Sid: "CRb2"}
	if list := state.Handovers(codeConfig(), codeNow); len(list) != 1 || list[0].Extension != "1001" {
		t.Errorf("handovers with a replaced credential = %+v", list)
	}
	if got, _ = mint(t, srv, state, CodeOptions{}); got["b"] != "minted" || got["a"] != "valid" {
		t.Errorf("after a new credential = %v", got)
	}
	// Expired codes are replaced without revoking them.
	later := func() time.Time { return codeNow.AddDate(0, 0, 31) }
	if got, _ = mint(t, srv, state, CodeOptions{Now: later}); got["a"] != "minted" || len(srv.revoked) != 0 {
		t.Errorf("after expiry = %v, revoked %v", got, srv.revoked)
	}
}

func TestRenewSelectedCode(t *testing.T) {
	srv, state := &codeServer{}, codeState()
	if _, err := mint(t, srv, state, CodeOptions{}); err != nil {
		t.Fatal(err)
	}
	old := state.Codes["a"]
	got, err := mint(t, srv, state, CodeOptions{Extensions: []string{" 1001", ""}, Renew: true})
	if err != nil || len(got) != 1 || got["a"] != "minted" {
		t.Fatalf("renew = %v, %v", got, err)
	}
	if len(srv.revoked) != 1 || !strings.HasSuffix(srv.revoked[0], "/ProvisionCodes/"+old.Sid) || state.Codes["a"].Code == old.Code {
		t.Errorf("revoked %v, code %q → %q", srv.revoked, old.Code, state.Codes["a"].Code)
	}
}

func TestMintCodesStopsWhenProvisioningIsOff(t *testing.T) {
	got, err := mint(t, &codeServer{status: 503}, codeState(), CodeOptions{})
	if !errors.Is(err, errProvisioningOff) || len(got) != 1 {
		t.Errorf("results = %v, err = %v", got, err)
	}
}

func TestMintCodesDryRun(t *testing.T) {
	state := codeState()
	e := &Executor{Target: Target{DryRun: true}, State: state}
	res, err := e.MintCodes(codeConfig(), CodeOptions{})
	if err != nil || len(res) != 4 || res[0].Status != "planned" || len(state.Codes) != 0 {
		t.Errorf("dry run = %+v, %v", res, err)
	}
}

func TestLedgerRecordsDomainName(t *testing.T) {
	_, base := newTenant(t)
	state := emptyState()
	execute(t, base, state)
	if got := state.Created["sip_domain:d-uuid-1"].Name; got != "pbx-example-com.vml.voice.tel" {
		t.Errorf("name after create = %q", got)
	}
	c := state.Created["sip_domain:d-uuid-1"]
	c.Name = "" // a ledger written before names were recorded
	state.Created["sip_domain:d-uuid-1"] = c
	execute(t, base, state)
	if got := state.Created["sip_domain:d-uuid-1"].Name; got == "" {
		t.Error("an update did not record the name")
	}
}

func TestMintCodesRefusesAnUnknownExtension(t *testing.T) {
	srv := &codeServer{}
	_, err := mint(t, srv, codeState(), CodeOptions{Extensions: []string{"1001", " 1O2 "}})
	if err == nil || !strings.Contains(err.Error(), `"1O2"`) || len(srv.minted) != 0 {
		t.Errorf("err = %v, created %v", err, srv.minted)
	}
}

func TestHandoversLeaveOutUnusableCodes(t *testing.T) {
	for name, change := range map[string]func(*model.Config, *State){
		"extension disabled": func(cfg *model.Config, _ *State) { cfg.Extensions[1].Enabled = false },
		"domain replaced": func(_ *model.Config, s *State) {
			s.Created["sip_domain:d"] = Created{Sid: "SD2", Name: "new.vml.voice.tel"}
		},
		"credential gone": func(_ *model.Config, s *State) { delete(s.Created, "credential:a") },
	} {
		cfg, state := codeConfig(), codeState()
		state.Codes = map[string]ProvisionCode{"a": {Code: "AAAA-0001", ExpiresAt: codeNow.AddDate(0, 0, 1), Domain: "site.vml.voice.tel", CredentialSid: "CRa"}}
		if list := state.Handovers(cfg, codeNow); len(list) != 1 {
			t.Fatalf("handovers = %+v", list)
		}
		change(cfg, state)
		if list := state.Handovers(cfg, codeNow); len(list) != 0 {
			t.Errorf("%s: handovers = %+v", name, list)
		}
	}
}
