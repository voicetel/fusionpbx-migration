package mapping

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
)

const showRegistrations = `reg_user,realm,token,url,expires,network_ip,network_port,network_proto,hostname,metadata
1002,PBX.example.com,abc,"sofia/internal/sip:1002@192.0.2.1:5060",1798300000,192.0.2.1,5060,udp,pbx,
1001,pbx.example.com,def,sofia/internal/sip:1001@192.0.2.2:5060,1798300000,192.0.2.2,5060,udp,pbx,
2003,pbx.example.com,ghi,sofia/internal/sip:2003@192.0.2.3:5060,1798300000,192.0.2.3,5060,udp,pbx,

3 total.
`

func TestEndpoints(t *testing.T) {
	srv := newPlatform(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != acct+"/SIP/Registrations" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		reg := func(user, domain, status string) map[string]any {
			return map[string]any{"aor": user + "@" + domain, "username": user, "domain": domain, "status": status, "user_agent": "Phone 1.0", "last_registered": nil}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"next_page_uri": nil, "registrations": []any{
			reg("1001", "Site.vml.voice.tel", "registered"),
			reg("1002", "site.vml.voice.tel", "expired"),
			reg("intruder", "site.vml.voice.tel", "registered"),
			reg("someone", "other.vml.voice.tel", "registered"),
		}})
	}))
	defer srv.Close()
	source, err := SourceRegistrations(strings.NewReader(showRegistrations))
	if err != nil {
		t.Fatal(err)
	}
	cfg := codeConfig()
	for i := range cfg.Extensions {
		if cfg.Extensions[i].Extension == "1003-desk" {
			cfg.Extensions[i].NumberAlias = "2003"
		}
	}
	got, err := executor(srv.URL, codeState()).Endpoints(cfg, source)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, p := range got {
		line := p.Extension + " " + p.Status
		if p.WasOnline {
			line += " was-online"
		}
		if p.Unexpected {
			line += " unexpected"
		}
		lines = append(lines, line)
	}
	want := []string{"1001 registered was-online", "1002 expired was-online", "1003-desk not-seen was-online", "1004 not-migrated", "intruder registered unexpected"}
	if !slices.Equal(lines, want) {
		t.Errorf("endpoints:\n got %q\nwant %q", lines, want)
	}

	missing, err := NotRegistered(got, []string{"1001", "1002@PBX.example.com", "1002", "1004"})
	if err != nil || !slices.Equal(missing, []string{"1002@pbx.example.com", "1004@pbx.example.com"}) {
		t.Errorf("missing = %v, %v", missing, err)
	}
	for _, bad := range []string{"9999", "intruder"} {
		if _, err := NotRegistered(got, []string{bad}); err == nil {
			t.Errorf("%s accepted as a requirement", bad)
		}
	}
}

func TestEndpointsOfAnotherAccount(t *testing.T) {
	s := codeState()
	s.AccountSid = "ACother"
	if _, err := executor("http://127.0.0.1:1", s).Endpoints(codeConfig(), nil); err == nil || !strings.Contains(err.Error(), "ACother") {
		t.Errorf("err = %v", err)
	}
}

func TestSourceRegistrationsRejectsOtherFiles(t *testing.T) {
	if _, err := SourceRegistrations(strings.NewReader("hello\n")); err == nil {
		t.Error("a file without the header was accepted")
	}
	if got, err := SourceRegistrations(strings.NewReader("reg_user,realm,token\n\n0 total.\n")); err != nil || len(got) != 0 {
		t.Errorf("empty list = %v, %v", got, err)
	}
}

func TestSourceRegistrationsZeroRowsWithoutHeader(t *testing.T) {
	for _, in := range []string{"\n0 total.\n", "0 total.\n", " \n  0 total.\n\n", "0 total.\r\n"} {
		got, err := SourceRegistrations(strings.NewReader(in))
		if err != nil || got == nil || len(got) != 0 {
			t.Errorf("zero-row output %q = %v, %v; want non-nil empty map", in, got, err)
		}
	}
	for _, in := range []string{"", "\n\n", "hello\n", "12 total.\nextra\n", "abc total.\n", "total.\n", "-1 total.\n", "12  total.\n"} {
		if _, err := SourceRegistrations(strings.NewReader(in)); err == nil {
			t.Errorf("invalid input %q was accepted", in)
		}
	}
}
