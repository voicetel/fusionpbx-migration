package devices

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"fusionpbx-migration/internal/mapping"
	"fusionpbx-migration/internal/model"
)

// apps is a fake of the provisioning API.
type apps struct {
	t        *testing.T
	phones   map[string]ImportDevice
	other    []string // MACs assigned to another account
	access   map[string]map[string]string
	requests []string
	fail     map[string][]int // request → statuses to answer first
	reverse  bool             // answer import results in reverse order
	warning  string           // top-level warning the answers carry
	refuses  []string         // setting names it does not know
	failNext int              // status of the import after such a refusal
	// Phone book state and older-dashboard behaviour.
	extensions      map[string]ImportExtension // domain_sid \x00 username
	phoneBooks      map[string]ImportPhoneBook // domain_sid
	receivedExt     []ImportExtension          // every extension row received, refused or not
	refuseExtension map[string]string          // key → reason
	refusePhoneBook map[string]string          // domain_sid → reason
	ignoreLists     bool                       // like an older dashboard that ignores the lists
	rejectLists     bool                       // like one whose strict decoder refuses them
}

func (a *apps) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/provisioning/")
	req := r.Method + " " + path
	a.requests = append(a.requests, req)
	if u, p, _ := r.BasicAuth(); u != "ACtest" || p != "key" {
		a.t.Errorf("credentials %q %q", u, p)
	}
	if st := a.fail[req]; len(st) > 0 {
		a.fail[req] = st[1:]
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(st[0])
		_, _ = w.Write([]byte(`{"error":"not now"}`))
		return
	}
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch {
	case req == "GET desk-phones":
		list := []map[string]string{}
		for mac, d := range a.phones {
			list = append(list, map[string]string{"mac": mac, "domain_sid": d.DomainSID})
		}
		reply(map[string]any{"devices": list})
	case req == "POST desk-phones/import":
		var in ImportPayload
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			a.t.Error(err)
		}
		if a.rejectLists && (len(in.Extensions) > 0 || len(in.PhoneBooks) > 0) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid JSON request body: json: unknown field \"extensions\""}`))
			return
		}
		results := []map[string]any{}
		for _, d := range in.Devices {
			if slices.Contains(a.other, d.MAC) {
				results = append(results, map[string]any{"mac": d.MAC, "result": "refused", "reason": "That MAC address is already assigned."})
				continue
			}
			if slices.ContainsFunc(a.refuses, func(name string) bool { _, has := d.Settings[name]; return has }) {
				results = append(results, map[string]any{"mac": d.MAC, "result": "refused", "reason": "Invalid settings."})
				if a.failNext != 0 {
					a.fail[req] = slices.Repeat([]int{a.failNext}, maxAttempts)
				}
				continue
			}
			result := "created"
			if _, ok := a.phones[d.MAC]; ok {
				result = "updated"
			}
			a.phones[d.MAC] = d
			results = append(results, map[string]any{"mac": d.MAC, "result": result})
		}
		if a.reverse {
			slices.Reverse(results)
		}
		out := map[string]any{"results": results}
		if a.warning != "" {
			out["warning"] = a.warning
		}
		if !a.ignoreLists {
			if len(in.Extensions) > 0 {
				a.receivedExt = append(a.receivedExt, in.Extensions...)
				extResults := make([]map[string]any, 0, len(in.Extensions))
				for _, ext := range in.Extensions {
					key := ext.DomainSID + "\x00" + ext.Username
					reason := a.refuseExtension[key]
					if reason == "" && ext.Name != nil && len([]rune(*ext.Name)) > 64 {
						reason = "Enter a name of at most 64 characters, without control characters, line breaks or braces, or leave it empty to show the number."
					}
					if reason != "" {
						extResults = append(extResults, map[string]any{
							"domain_sid": ext.DomainSID, "username": ext.Username, "result": "refused", "reason": reason})
						continue
					}
					a.extensions[key] = ext
					extResults = append(extResults, map[string]any{
						"domain_sid": ext.DomainSID, "username": ext.Username, "result": "saved"})
				}
				out["extensions"] = extResults
			}
			if len(in.PhoneBooks) > 0 {
				bookResults := make([]map[string]any, 0, len(in.PhoneBooks))
				for _, book := range in.PhoneBooks {
					if reason := a.refusePhoneBook[book.DomainSID]; reason != "" {
						bookResults = append(bookResults, map[string]any{
							"domain_sid": book.DomainSID, "result": "refused", "reason": reason})
						continue
					}
					a.phoneBooks[book.DomainSID] = book
					bookResults = append(bookResults, map[string]any{"domain_sid": book.DomainSID, "result": "saved"})
				}
				out["phone_books"] = bookResults
			}
		}
		reply(out)
	case r.Method == "PUT":
		var in map[string]string
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in["password"] == "" {
			in["password"] = "Generated-Pass-1"
		}
		a.access[strings.TrimPrefix(path, "access/")] = in
		out := map[string]string{"username": in["username"], "password": in["password"]}
		if a.warning != "" {
			out["warning"] = a.warning
		}
		reply(out)
	case r.Method == "DELETE":
		mac := strings.TrimPrefix(path, "desk-phones/")
		_, had := a.phones[mac]
		delete(a.phones, mac)
		reply(map[string]any{"deleted": had, "mac": mac})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func newApps(t *testing.T) (*apps, *Client) {
	t.Helper()
	a := &apps{t: t, phones: map[string]ImportDevice{}, access: map[string]map[string]string{}, fail: map[string][]int{},
		extensions: map[string]ImportExtension{}, phoneBooks: map[string]ImportPhoneBook{},
		refuseExtension: map[string]string{}, refusePhoneBook: map[string]string{}}
	srv := httptest.NewServer(a)
	t.Cleanup(srv.Close)
	return a, &Client{BaseURL: srv.URL + "/", AccountSid: "ACtest", APIKey: "key", Sleep: func(time.Duration) {}}
}

func site(macs ...string) *model.Config {
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "dom-1", Name: "pbx.example.com", Settings: map[string]string{
			"global.provision/http_auth_username/text": "phones", "global.provision/http_auth_enabled/boolean": "true", "provision/http_auth_password/array": "Phones-Pass-1"}}},
		Extensions: []model.Extension{{UUID: "ext-1", DomainUUID: "dom-1", Extension: "1001", Enabled: true},
			{UUID: "ext-2", DomainUUID: "dom-1", Extension: "1002", Enabled: true}},
	}
	for _, mac := range macs {
		cfg.Devices = append(cfg.Devices, baseDevice(mac, "yealink/t54w"))
	}
	return cfg
}

func mapped() *mapping.State {
	return &mapping.State{AccountSid: "ACtest", Created: map[string]mapping.Created{
		"sip_domain:dom-1": {Sid: "SD1", Kind: "sip_domain"}, "credential:ext-1": {Sid: "CR1", Kind: "credential"}}}
}

func importer(c *Client, s *mapping.State) *Importer {
	return &Importer{Client: c, State: s, Account: "ACtest", Access: AccessAuto}
}

func run(t *testing.T, im *Importer, cfg *model.Config) string {
	t.Helper()
	doc, err := Translate(cfg, Options{})
	if err != nil {
		t.Fatal(err)
	}
	res, err := im.Run(cfg, doc)
	if err != nil {
		t.Fatalf("%v (%+v)", err, res)
	}
	return summary(res)
}

func summary(res []Result) string {
	var lines []string
	for _, r := range res {
		lines = append(lines, r.Subject+"="+r.Status)
	}
	return strings.Join(lines, " ")
}

const mac1, mac2, mac3 = "001565aabb01", "001565aabb02", "001565aabb03"

func TestImport(t *testing.T) {
	a, c := newApps(t)
	state, cfg := mapped(), site(mac1, mac2, mac3)
	cfg.Devices[1].Lines[0].ExtensionUUID = "ext-2" // no credential in the ledger
	a.other = []string{mac3}
	a.fail["POST desk-phones/import"] = []int{429, 503}
	im := importer(c, state)
	im.AllowedCIDRs = []string{"192.0.2.0/24"}
	saves := 0
	im.Persist = func(*mapping.State) error { saves++; return nil }

	if got, want := run(t, im, cfg), mac2+"=skipped access pbx.example.com=created "+mac1+"=created "+mac3+"=failed"; got != want {
		t.Errorf("results = %s\nwant      %s", got, want)
	}
	if d := a.phones[mac1]; d.DomainSID != "SD1" || d.CredentialSID != "CR1" || string(d.AllowedCIDRs) != `["192.0.2.0/24"]` {
		t.Errorf("phone = %+v", d)
	}
	if acc := a.access["SD1"]; acc["username"] != "phones" || acc["password"] != "Phones-Pass-1" {
		t.Errorf("access = %v, want FusionPBX's own", acc)
	}
	if i, j := slices.Index(a.requests, "PUT access/SD1"), slices.Index(a.requests, "POST desk-phones/import"); i < 0 || i > j {
		t.Errorf("the credential must come before the phones: %v", a.requests)
	}
	if len(state.Devices) != 1 || state.Devices[mac1].DeviceUUID != "d-"+mac1 || saves == 0 {
		t.Errorf("ledger = %+v, %d saves", state.Devices, saves)
	}

	if got, want := run(t, im, site(mac1)), "access pbx.example.com=unchanged "+mac1+"=updated"; got != want {
		t.Errorf("re-run = %s, want %s", got, want)
	}
	if state.Devices[mac1].Adopted {
		t.Error("a phone of ours became adopted")
	}
}

func TestNormalizeAllowedCIDRs(t *testing.T) {
	got, err := NormalizeAllowedCIDRs([]string{" 198.51.100.0/24 ", "203.0.113.9", "198.51.100.0/24"})
	if err != nil || !slices.Equal(got, []string{"198.51.100.0/24", "203.0.113.9/32"}) {
		t.Fatalf("NormalizeAllowedCIDRs = %v, %v", got, err)
	}
	if got, err := NormalizeAllowedCIDRs(nil); err != nil || got != nil {
		t.Errorf("nil = %v, %v", got, err)
	}
	if got, err := NormalizeAllowedCIDRs([]string{"", "  "}); err != nil || got != nil {
		t.Errorf("blank = %v, %v", got, err)
	}
	if _, err := NormalizeAllowedCIDRs([]string{"not-a-cidr"}); err == nil || !strings.Contains(err.Error(), "not an IP address or CIDR") {
		t.Errorf("invalid CIDR: %v", err)
	}
	many := make([]string, MaxAllowedCIDRs+1)
	for i := range many {
		many[i] = fmt.Sprintf("192.0.2.%d", i)
	}
	if _, err := NormalizeAllowedCIDRs(many); err == nil || !strings.Contains(err.Error(), "at most 16") {
		t.Errorf("too many: %v", err)
	}
}

func TestImportRejectsInvalidAllowedCIDRsBeforeRequests(t *testing.T) {
	state := mapped()
	im := &Importer{State: state, DryRun: true, Access: AccessAuto, AllowedCIDRs: []string{"not-a-cidr"}}
	doc, err := Translate(site(mac1), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := im.Run(site(mac1), doc); err == nil || !strings.Contains(err.Error(), "--allowed-cidr") {
		t.Fatalf("invalid allowed CIDRs accepted: %v", err)
	}
}

// A run without --allowed-cidr omits the field, so restrictions set on an
// earlier run or in VoiceML Apps stay: nil is not the same as [].
func TestImportWithoutAllowedCIDRsOmitsTheField(t *testing.T) {
	a, c := newApps(t)
	state, cfg := mapped(), site(mac1)
	im := importer(c, state)
	if got, want := run(t, im, cfg), "access pbx.example.com=created "+mac1+"=created"; got != want {
		t.Fatalf("results = %s, want %s", got, want)
	}
	if d := a.phones[mac1]; len(d.AllowedCIDRs) != 0 {
		t.Errorf("allowed_cidrs sent as %s, want the field left out", d.AllowedCIDRs)
	}
	// An explicit empty list is still sent as [] to clear a restriction.
	a2, c2 := newApps(t)
	im2 := importer(c2, mapped())
	im2.AllowedCIDRs = []string{}
	if got, want := run(t, im2, site(mac1)), "access pbx.example.com=created "+mac1+"=created"; got != want {
		t.Fatalf("results = %s, want %s", got, want)
	}
	if d := a2.phones[mac1]; string(d.AllowedCIDRs) != "[]" {
		t.Errorf("explicit empty allowed_cidrs sent as %s, want []", d.AllowedCIDRs)
	}
}

func TestImportDryRunSendsNothing(t *testing.T) {
	state := mapped()
	im := &Importer{State: state, DryRun: true, Access: AccessAuto} // no client: any request would panic
	if got, want := run(t, im, site(mac1)), "access pbx.example.com=planned "+mac1+"=planned"; got != want {
		t.Errorf("results = %s, want %s", got, want)
	}
	if len(state.Devices)+len(state.ProvisioningAccess) != 0 {
		t.Error("the dry run wrote to the ledger")
	}
}

func TestImportStopsWithoutAccessCredential(t *testing.T) {
	a, c := newApps(t)
	a.fail["PUT access/SD1"] = []int{409}
	cfg := site(mac1)
	doc, _ := Translate(cfg, Options{})
	if _, err := importer(c, mapped()).Run(cfg, doc); err == nil || len(a.phones) != 0 {
		t.Errorf("err = %v, phones = %v", err, a.phones)
	}
}

// Phones that FusionPBX never asked for the password do not have it.
func TestAccessThatPhonesDoNotHave(t *testing.T) {
	const known, unknown = "only need the new address", "to be entered on the phones"
	for name, tc := range map[string]struct {
		set  map[string]string
		want string
	}{
		"asked":             {nil, known},
		"basic":             {map[string]string{"provision/http_auth_type/text": "basic"}, known},
		"off in the domain": {map[string]string{"provision/http_auth_enabled/boolean": "false"}, unknown},
		"off":               {map[string]string{"global.provision/http_auth_enabled/boolean": "false"}, unknown},
		"another type":      {map[string]string{"provision/http_auth_type/text": "none"}, unknown},
	} {
		t.Run(name, func(t *testing.T) {
			a, c := newApps(t)
			cfg := site(mac1)
			maps.Copy(cfg.Domains[0].Settings, tc.set)
			doc, err := Translate(cfg, Options{})
			if err != nil {
				t.Fatal(err)
			}
			res, err := importer(c, mapped()).Run(cfg, doc)
			if err != nil {
				t.Fatal(err)
			}
			if i := slices.IndexFunc(res, func(r Result) bool { return strings.HasPrefix(r.Subject, "access ") }); i < 0 || !strings.Contains(res[i].Detail, tc.want) {
				t.Errorf("results = %+v, want %q", res, tc.want)
			}
			if got := a.access["SD1"]["password"]; got != "Phones-Pass-1" {
				t.Errorf("password = %q", got)
			}
		})
	}
}

// VoiceML Apps has the credential by the sid of the SIP domain, and serves the
// phones of a domain without one to anybody.
func TestAccessOfADomainMadeAgain(t *testing.T) {
	for name, change := range map[string]func(*mapping.State){
		"another sid": func(s *mapping.State) {
			s.Created["sip_domain:dom-1"] = mapping.Created{Sid: "SD2", Kind: "sip_domain"}
		},
		"older ledger": func(s *mapping.State) {
			s.ProvisioningAccess["dom-1"] = mapping.AccessCredential{Username: "phones", Password: "Phones-Pass-1"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			a, c := newApps(t)
			state, cfg := mapped(), site(mac1)
			run(t, importer(c, state), cfg)
			change(state)
			clear(a.access)
			a.requests = nil
			cfg.Domains[0].Settings = nil // the phones keep what they have, whatever the source says now
			if got, want := run(t, importer(c, state), cfg), "access pbx.example.com=created "+mac1+"=updated"; got != want {
				t.Errorf("results = %s, want %s", got, want)
			}
			sid := state.Created["sip_domain:dom-1"].Sid
			if acc := a.access[sid]; acc["username"] != "phones" || acc["password"] != "Phones-Pass-1" {
				t.Errorf("access of %s = %v", sid, acc)
			}
			if i, j := slices.Index(a.requests, "PUT access/"+sid), slices.Index(a.requests, "POST desk-phones/import"); i < 0 || i > j {
				t.Errorf("the credential must come before the phones: %v", a.requests)
			}
			if got, want := run(t, importer(c, state), cfg), "access pbx.example.com=unchanged "+mac1+"=updated"; got != want {
				t.Errorf("next run = %s, want %s", got, want)
			}
		})
	}
}

// A phone that was there before is in the ledger after the first run. The
// credential of its domain has to stay all the same.
func TestAccessOfAdoptedPhonesStays(t *testing.T) {
	a, c := newApps(t)
	a.phones[mac2] = ImportDevice{DomainSID: "SD1"}
	state, cfg := mapped(), site(mac1, mac2)
	for i := range 3 {
		got := run(t, importer(c, state), cfg)
		if !strings.HasPrefix(got, "access pbx.example.com=skipped ") {
			t.Errorf("run %d = %s", i+1, got)
		}
	}
	if len(a.access) != 0 || len(state.ProvisioningAccess) != 0 {
		t.Errorf("credential replaced: %v, ledger %v", a.access, state.ProvisioningAccess)
	}

	// The ledger has one, for the SIP domain before this one: the phones know it.
	state.ProvisioningAccess = map[string]mapping.AccessCredential{"dom-1": {DomainSid: "SD0", Username: "phones", Password: "Phones-Pass-1"}}
	if got := run(t, importer(c, state), cfg); !strings.HasPrefix(got, "access pbx.example.com=created ") || a.access["SD1"]["password"] != "Phones-Pass-1" {
		t.Errorf("results = %s, access %v", got, a.access)
	}
}

func TestAccessModes(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*Importer, *model.Config, *apps)
		want   string // user/password on the server, "" = untouched
	}{
		"weak source password": {func(_ *Importer, cfg *model.Config, _ *apps) {
			cfg.Domains[0].Settings["provision/http_auth_password/array"] = "555555"
		}, "phones/Generated-Pass-1"},
		"no source credential": {func(_ *Importer, cfg *model.Config, _ *apps) { cfg.Domains[0].Settings = nil }, "provision/Generated-Pass-1"},
		"generate":             {func(im *Importer, _ *model.Config, _ *apps) { im.Access = AccessGenerate }, "phones/Generated-Pass-1"},
		"none":                 {func(im *Importer, _ *model.Config, _ *apps) { im.Access = AccessNone }, ""},
		"domain in use": {func(_ *Importer, _ *model.Config, a *apps) {
			a.phones["aaaaaaaaaaaa"] = ImportDevice{DomainSID: "SD1"}
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			a, c := newApps(t)
			im, cfg := importer(c, mapped()), site(mac1)
			tc.change(im, cfg, a)
			run(t, im, cfg)
			got := ""
			if acc := a.access["SD1"]; acc != nil {
				got = acc["username"] + "/" + acc["password"]
			}
			if got != tc.want {
				t.Errorf("credential = %q, want %q", got, tc.want)
			}
			if _, ok := a.phones[mac1]; !ok {
				t.Error("the phone was not imported")
			}
		})
	}
	if _, err := ParseAccessMode("maybe"); err == nil {
		t.Error("an unknown mode was accepted")
	}
}

func TestRemoveKeepsAdoptedPhones(t *testing.T) {
	a, c := newApps(t)
	a.phones[mac2] = ImportDevice{DomainSID: "SD1"}
	state := mapped()
	im := importer(c, state)
	run(t, im, site(mac1, mac2))
	if !state.Devices[mac2].Adopted {
		t.Fatal("a phone that was there before is not marked")
	}
	res, err := im.Remove(false)
	if err != nil || summary(res) != mac1+"=deleted "+mac2+"=kept" || len(a.phones) != 1 {
		t.Errorf("%s, %v, left %v", summary(res), err, a.phones)
	}
	if res, _ = im.Remove(true); summary(res) != mac2+"=deleted" || len(state.Devices) != 0 {
		t.Errorf("with adopted: %s, ledger %v", summary(res), state.Devices)
	}
}

func TestImportRefusesAnotherAccountsLedger(t *testing.T) {
	_, c := newApps(t)
	im := importer(c, mapped())
	im.Account = "ACother"
	if _, err := im.Run(site(mac1), Document{}); err == nil {
		t.Error("accepted")
	}
}

func TestClientRetriesAndGivesUp(t *testing.T) {
	a, c := newApps(t)
	var slept []time.Duration
	c.Sleep = func(d time.Duration) { slept = append(slept, d) }
	a.fail["GET desk-phones"] = []int{429, 500, 502, 503}
	if _, err := c.list(); err == nil || !strings.Contains(err.Error(), "not now") || len(slept) != 3 || slept[0] != time.Minute {
		t.Errorf("err = %v, slept %v", err, slept)
	}
	a.fail["GET desk-phones"], slept = []int{401}, nil
	if _, err := c.list(); err == nil || len(slept) != 0 {
		t.Errorf("a refusal was retried: %v %v", err, slept)
	}
}

func TestImportSendsPhoneBookNamesHiddenAndSwitch(t *testing.T) {
	a, c := newApps(t)
	state, cfg := mapped(), site(mac1)
	state.Created["credential:ext-2"] = mapping.Created{Sid: "CR2", Kind: "credential"}
	cfg.Extensions[0].DirectoryName = "Alice Smith"
	cfg.Extensions[0].DirectoryVisible = true
	cfg.Extensions[1].DirectoryName = "Bob"
	cfg.Extensions[1].DirectoryVisible = false
	cfg.Domains[0].Settings["provision/contact_extensions/boolean"] = "false"

	res, err := importer(c, state).Run(cfg, func() Document {
		doc, err := Translate(cfg, Options{})
		if err != nil {
			t.Fatal(err)
		}
		return doc
	}())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res {
		if r.Status == "failed" || r.Status == "warning" {
			t.Errorf("unexpected result %+v", r)
		}
	}
	first := a.extensions["SD1\x001001"]
	if first.Name == nil || *first.Name != "Alice Smith" || first.Hidden == nil || *first.Hidden {
		t.Errorf("1001 entry = %+v", first)
	}
	second := a.extensions["SD1\x001002"]
	if second.Name == nil || *second.Name != "Bob" || second.Hidden == nil || !*second.Hidden {
		t.Errorf("1002 entry = %+v", second)
	}
	if book := a.phoneBooks["SD1"]; book.Enabled == nil || *book.Enabled {
		t.Errorf("phone book switch = %+v, want off", book)
	}
	if a.phones[mac1].MAC != mac1 {
		t.Error("phone not imported")
	}
}

func TestImportReportsLongNameAndRefusedPhoneBookRows(t *testing.T) {
	a, c := newApps(t)
	state, cfg := mapped(), site(mac1)
	longName := strings.Repeat("A", 65)
	cfg.Extensions[0].DirectoryName = longName
	cfg.Extensions[0].DirectoryVisible = true
	a.refusePhoneBook["SD1"] = "That domain is not one of this account's SIP domains that map for registration."
	doc, err := Translate(cfg, Options{})
	if err != nil {
		t.Fatal(err)
	}
	res, err := importer(c, state).Run(cfg, doc)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.receivedExt) != 1 || a.receivedExt[0].Name == nil || *a.receivedExt[0].Name != longName {
		t.Fatalf("received extension = %+v, want the full 65-character name", a.receivedExt)
	}
	var extFailed, bookFailed bool
	for _, r := range res {
		if r.Subject == "phone book entry 1001@pbx.example.com" && r.Status == "failed" {
			extFailed = strings.Contains(r.Detail, "64 characters")
		}
		if r.Subject == "phone book pbx.example.com" && r.Status == "failed" {
			bookFailed = r.Detail == "That domain is not one of this account's SIP domains that map for registration."
		}
	}
	if !extFailed || !bookFailed {
		t.Fatalf("results = %+v, want refused extension row and phone book row", res)
	}
	if _, ok := a.phones[mac1]; !ok {
		t.Error("one refused phone book row must not block the phone import")
	}
}

func TestImportOlderDashboardIgnoresOrRejectsLists(t *testing.T) {
	for name, old := range map[string]func(*apps){
		"ignores lists": func(a *apps) { a.ignoreLists = true },
		"rejects lists": func(a *apps) { a.rejectLists = true },
	} {
		t.Run(name, func(t *testing.T) {
			a, c := newApps(t)
			state, cfg := mapped(), site(mac1)
			old(a)
			doc, err := Translate(cfg, Options{})
			if err != nil {
				t.Fatal(err)
			}
			res, err := importer(c, state).Run(cfg, doc)
			if err != nil {
				t.Fatalf("older dashboard stopped the import: %v", err)
			}
			var warned bool
			for _, r := range res {
				if r.Status == "warning" && r.Subject == "phone book" {
					warned = true
				}
				if r.Status == "failed" {
					t.Errorf("unexpected failure %+v", r)
				}
			}
			if !warned {
				t.Fatalf("results = %+v, want a warning that the lists were not applied", res)
			}
			if _, ok := a.phones[mac1]; !ok || len(state.Devices) != 1 {
				t.Errorf("phones = %+v, ledger = %+v, want the phone imported", a.phones, state.Devices)
			}
			if len(a.extensions) != 0 || len(a.phoneBooks) != 0 {
				t.Errorf("lists were applied: extensions %+v, phone books %+v", a.extensions, a.phoneBooks)
			}
		})
	}
}

func TestImportSendsPhoneBookWithoutPhones(t *testing.T) {
	a, c := newApps(t)
	state := mapped()
	cfg := &model.Config{
		Domains:    []model.Domain{{UUID: "dom-1", Name: "pbx.example.com"}},
		Extensions: []model.Extension{{UUID: "ext-1", DomainUUID: "dom-1", Extension: "1001", Enabled: true, DirectoryVisible: true, DirectoryName: "Alice"}},
	}
	doc, err := Translate(cfg, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := importer(c, state).Run(cfg, doc); err != nil {
		t.Fatal(err)
	}
	if ext := a.extensions["SD1\x001001"]; ext.Name == nil || *ext.Name != "Alice" {
		t.Errorf("extension = %+v", ext)
	}
	if len(a.phones) != 0 {
		t.Errorf("phones = %+v, want none", a.phones)
	}
}

func TestImportListChunksRespectsAPILimit(t *testing.T) {
	exts := make([]ImportExtension, 1001)
	for i := range exts {
		exts[i] = ImportExtension{DomainSID: "SD1", Username: fmt.Sprint(i)}
	}
	books := []ImportPhoneBook{{DomainSID: "SD1"}, {DomainSID: "SD2"}}
	chunks := importListChunks(ImportPayload{Extensions: exts, PhoneBooks: books})
	if len(chunks) != 2 || len(chunks[0].extensions) != 1000 || len(chunks[0].phoneBooks) != 2 || len(chunks[1].extensions) != 1 || len(chunks[1].phoneBooks) != 0 {
		t.Fatalf("chunks = %d %d/%d %d/%d", len(chunks), len(chunks[0].extensions), len(chunks[0].phoneBooks), len(chunks[1].extensions), len(chunks[1].phoneBooks))
	}
	if got := importListChunks(ImportPayload{Devices: []ImportDevice{{MAC: mac1}}}); len(got) != 0 {
		t.Fatalf("chunks without lists = %+v", got)
	}
}

func TestBatches(t *testing.T) {
	many := make([]ImportDevice, 450)
	for i := range many {
		many[i].MAC = fmt.Sprint(i)
	}
	if b := batches(many); len(b) != 3 || len(b[0]) != 200 || len(b[2]) != 50 {
		t.Errorf("%d batches", len(b))
	}
	big := ImportDevice{Settings: map[string]any{"x": strings.Repeat("x", 3<<20)}}
	if b := batches([]ImportDevice{big, big}); len(b) != 2 {
		t.Errorf("%d batches for two large phones", len(b))
	}
}

func TestImportPairsResultsByMACNotIndex(t *testing.T) {
	a, c := newApps(t)
	a.reverse = true // API answers in the opposite order
	a.other = []string{mac2}
	state, cfg := mapped(), site(mac1, mac2)
	im := importer(c, state)
	got := run(t, im, cfg)
	if !strings.Contains(got, mac1+"=created") || !strings.Contains(got, mac2+"=failed") {
		t.Fatalf("results = %s, want %s created and %s failed", got, mac1, mac2)
	}
	if len(state.Devices) != 1 || state.Devices[mac1].DeviceUUID != "d-"+mac1 {
		t.Errorf("ledger = %+v, want only %s with its own DeviceUUID", state.Devices, mac1)
	}
	if _, ok := state.Devices[mac2]; ok {
		t.Errorf("refused phone %s recorded as imported: %+v", mac2, state.Devices)
	}
}

func TestImportUnmappedAdditionalLineIsWarningNotSkippedPhone(t *testing.T) {
	a, c := newApps(t)
	state, cfg := mapped(), site(mac1)
	cfg.Devices[0].Lines = append(cfg.Devices[0].Lines, model.DeviceLine{
		LineNumber: "2", ExtensionUUID: "ext-2", Extension: "1002", Enabled: true,
	})
	im := importer(c, state)
	got := run(t, im, cfg)
	if strings.Contains(got, mac1+"=skipped") {
		t.Fatalf("phone imported with a dropped line must not be reported skipped: %s", got)
	}
	if !strings.Contains(got, mac1+"=warning") || !strings.Contains(got, mac1+"=created") {
		t.Errorf("results = %s, want warning + created for %s", got, mac1)
	}
	if _, ok := state.Devices[mac1]; !ok || len(a.phones[mac1].AdditionalLines) != 0 {
		t.Errorf("phone/ledger state: phones=%+v ledger=%+v", a.phones, state.Devices)
	}
}

// TestImportSurfacesZeroTouchWarning: the answer's top-level safe `warning`
// (the device writes succeeded, but the account's zero-touch registrations
// could not be scheduled) must reach the results as a warning, not vanish —
// the phones are imported, so it is not a failure (task #170).
func TestImportSurfacesZeroTouchWarning(t *testing.T) {
	a, c := newApps(t)
	state, cfg := mapped(), site(mac1)
	a.warning = "zero-touch registrations could not be scheduled; they keep their current provisioning URL until the next lease"
	im := importer(c, state)
	im.AllowedCIDRs = []string{"192.0.2.0/24"}

	res, err := im.Run(cfg, func() Document {
		t.Helper()
		doc, err := Translate(cfg, Options{})
		if err != nil {
			t.Fatal(err)
		}
		return doc
	}())
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	var warnings []Result
	var imported bool
	for _, r := range res {
		if r.Status == "warning" {
			warnings = append(warnings, r)
		}
		if r.Status == "created" && r.Subject == mac1 {
			imported = true
		}
	}
	if !imported {
		t.Fatalf("the phone must be imported despite the warning: %+v", res)
	}
	if len(warnings) != 2 { // one for the import, one for the access set
		t.Fatalf("want 2 warning results (import + access), got %+v", res)
	}
	for _, w := range warnings {
		if w.Subject != "zero-touch" || !strings.Contains(w.Detail, "zero-touch") {
			t.Errorf("warning result = %+v", w)
		}
	}
	if a.phones[mac1].MAC != mac1 {
		t.Errorf("the phone must still be stored: %+v", a.phones)
	}
}
