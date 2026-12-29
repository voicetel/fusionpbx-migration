package mapping

import (
	"net/url"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
	"fusionpbx-migration/internal/runtime"
)

const (
	acme    = "acme.vml.voice.tel"
	derived = "pbx-example-com.vml.voice.tel"
)

// checkName compares the domain's name in the ledger and in runtime.json, and
// checks that the runtime knows a phone that calls from it.
func checkName(t *testing.T, state *State, cfg *model.Config, want string) {
	t.Helper()
	if got := state.Created["sip_domain:d-uuid-1"].Name; got != want {
		t.Errorf("the ledger has %q, want %q", got, want)
	}
	if got := cfg.Provisioned.SIPDomains["pbx.example.com"]; got != want {
		t.Errorf("the runtime document has %q, want %q", got, want)
	}
	call := runtime.New(cfg).Webhook("d-uuid-1", "voice", nil, url.Values{
		"CallSid": {"CA1"}, "From": {"sip:1000@" + want}, "To": {"sip:1001@" + want}}).Call
	if call.Caller == nil || call.Context != "pbx.example.com" {
		t.Errorf("a phone's call from %s: caller %v, context %q", want, call.Caller, call.Context)
	}
}

func TestSIPDomainKeepsItsName(t *testing.T) {
	_, base := newTenant(t)
	state, cfg, o := emptyState(), testConfig(), opts()
	o.DomainLabels = map[string]string{"pbx.example.com": "acme"}
	executeConfig(t, base, state, cfg, o)
	checkName(t, state, cfg, acme)

	// Again without the label, and with a domain that would get this name.
	cfg, o = testConfig(), opts()
	cfg.Domains = append(cfg.Domains, model.Domain{UUID: "d-uuid-2", Name: "acme"})
	o.SIPDomainNames = state.SIPDomainNames()
	wantCounts(t, executeConfig(t, base, state, cfg, o), 1, 0, planned, 4, 0) // its application
	checkName(t, state, cfg, acme)
	plan, err := Plan(cfg, o)
	if err != nil {
		t.Fatal(err)
	}
	skipped := ""
	for _, op := range plan.Ops {
		if op.Kind == "sip_domain" {
			skipped += op.SkipReason
		}
	}
	if !strings.Contains(skipped, acme+" is already the SIP domain of pbx.example.com") {
		t.Errorf("the second domain: %q", skipped)
	}
}

func TestSIPDomainIsNotRenamed(t *testing.T) {
	for name, c := range map[string]struct {
		labels map[string]string
		suffix string
		ok     bool
	}{
		"no options":     {ok: true},
		"same label":     {labels: map[string]string{"pbx.example.com": " Acme "}, ok: true},
		"same suffix":    {suffix: "vml.voice.tel", ok: true},
		"another label":  {labels: map[string]string{"pbx.example.com": "other"}},
		"another suffix": {suffix: "sip.example.net"},
	} {
		o := opts()
		o.DomainLabels, o.SIPDomainSuffix = c.labels, c.suffix
		o.SIPDomainNames = map[string]string{"d-uuid-1": acme}
		plan, err := Plan(testConfig(), o)
		switch {
		case c.ok && (err != nil || plan.SIPDomains["pbx.example.com"] != acme):
			t.Errorf("%s: %v", name, err)
		case !c.ok && (err == nil || !strings.Contains(err.Error(), acme)):
			t.Errorf("%s: error %v", name, err)
		}
	}
}

// A ledger that an earlier version gave the wrong name gets the one VoiceML has.
func TestWrongSIPDomainNameIsCorrected(t *testing.T) {
	n, base := newTenant(t)
	state, cfg, o := emptyState(), testConfig(), opts()
	o.DomainLabels = map[string]string{"pbx.example.com": "acme"}
	executeConfig(t, base, state, cfg, o)
	entry := state.Created["sip_domain:d-uuid-1"]
	entry.Name = derived
	state.Created["sip_domain:d-uuid-1"] = entry

	cfg, o = testConfig(), opts()
	o.SIPDomainNames = state.SIPDomainNames()
	res := executeConfig(t, base, state, cfg, o)
	checkName(t, state, cfg, acme)
	if note := res.Results[0].Note; !strings.Contains(note, derived) {
		t.Errorf("note %q", note)
	}
	if got := n.rows["/SIP/Domains"][0]["domain_name"]; got != acme {
		t.Errorf("VoiceML has %v", got)
	}
}
