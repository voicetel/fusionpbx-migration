package mapping

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// An update that fails must not take the resource from the runtime document.
func TestFailedUpdateKeepsProvisioned(t *testing.T) {
	w := &wireTenant{}
	refuse := false
	next := w.handler(t)
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if refuse && r.Method == "POST" {
			http.Error(rw, "down", http.StatusServiceUnavailable)
			return
		}
		next.ServeHTTP(rw, r)
	}))
	defer srv.Close()

	state := &State{Created: map[string]Created{}}
	_, before := liveRun(t, srv.URL, state, nil)
	refuse = true
	res, after := liveRun(t, srv.URL, state, nil)
	if res.Failed == 0 {
		t.Fatal("the second run was to fail")
	}
	b, a := before.Provisioned, after.Provisioned
	if len(b.SIPDomainSids) == 0 || len(b.Extensions) == 0 || len(b.PhoneNumbers) == 0 {
		t.Fatalf("first run: %+v", b)
	}
	for uuid, sid := range b.SIPDomainSids {
		if a.SIPDomainSids[uuid] != sid {
			t.Errorf("SIP domain %s: %q, want %q", uuid, a.SIPDomainSids[uuid], sid)
		}
	}
	if len(a.Extensions) != len(b.Extensions) || len(a.PhoneNumbers) != len(b.PhoneNumbers) {
		t.Errorf("extensions %v, numbers %v", a.Extensions, a.PhoneNumbers)
	}
}

func TestLeftovers(t *testing.T) {
	state := &State{Created: map[string]Created{
		"credential:kept":            {Kind: "credential", Sid: "CR0", Path: "/c/CR0"},
		"credential:off":             {Kind: "credential", Sid: "CR1", Path: "/c/CR1"},
		"credential:gone":            {Kind: "credential", Sid: "CR2", Path: "/c/CR2"},
		"ip_address:a1:192.0.2.1/32": {Kind: "ip_address", Sid: "IP1", Path: "/i/IP1"},
		"byoc_trunk:g1":              {Kind: "byoc_trunk", Sid: "BY1"},
		"phone:+16315550104":         {Kind: "phone_number", Sid: "PN1"},
	}}
	cfg := &model.Config{
		Extensions: []model.Extension{{UUID: "off", Extension: "102"}},
		ACLs:       []model.AccessControl{{UUID: "a1", Name: "lan"}},
		Gateways:   []model.Gateway{{UUID: "g1", Name: "acme"}},
	}
	plan := &PlanResult{Ops: []Op{{Key: "credential:kept"}, {Kind: "credential", SkipReason: "no password"}}}
	var got []string
	for _, l := range state.Leftovers(plan, cfg) {
		got = append(got, strings.Join([]string{l.Kind, l.Name, l.Path}, "|"))
	}
	want := []string{
		"byoc_trunk|gateway acme|BY1",
		"credential|gone (no longer in FusionPBX)|/c/CR2",
		"credential|extension 102|/c/CR1",
		"ip_address|ACL lan 192.0.2.1/32|/i/IP1",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}
