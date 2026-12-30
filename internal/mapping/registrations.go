package mapping

import (
	"bufio"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"fusionpbx-migration/internal/model"
)

// Endpoint states, from worst to best.
const (
	EndpointNotMigrated = "not-migrated" // no credential: nothing can register as it
	EndpointNever       = "not-seen"     // no registration on record
	EndpointExpired     = "expired"      // one had, and no longer is
	EndpointRegistered  = "registered"
)

// Endpoint is the registration state of one extension on VoiceML.
type Endpoint struct {
	Extension  string `json:"extension"`
	Domain     string `json:"domain"`     // FusionPBX domain
	SIPDomain  string `json:"sip_domain"` // "" when it has none
	Status     string `json:"status"`
	UserAgent  string `json:"user_agent,omitempty"`
	LastSeen   string `json:"last_registered,omitempty"`
	WasOnline  bool   `json:"was_registered_on_source,omitempty"`
	Unexpected bool   `json:"unexpected,omitempty"` // registered, but not a migrated extension
}

// Name is <extension>@<FusionPBX domain>.
func (e Endpoint) Name() string { return e.Extension + "@" + e.Domain }

// Endpoints reads the tenant's SIP registrations and matches them with the
// enabled extensions. source holds what was registered on FusionPBX
// (SourceRegistrations; nil when unknown).
func (e *Executor) Endpoints(cfg *model.Config, source map[string]bool) ([]Endpoint, error) {
	if owner := e.State.AccountSid; owner != "" && owner != e.Target.AccountSid {
		return nil, fmt.Errorf("mapping: the state ledger belongs to account %s, not %s", owner, e.Target.AccountSid)
	}
	rows, err := e.Client.List("/SIP/Registrations", "registrations")
	if err != nil {
		return nil, err
	}
	seen := map[string]map[string]any{}
	for _, row := range rows {
		aor, _ := row["aor"].(string)
		seen[strings.ToLower(aor)] = row
	}
	text := func(row map[string]any, k string) string { v, _ := row[k].(string); return v }

	domains := map[string]string{} // uuid → name
	bySIP := map[string]string{}   // SIP domain → FusionPBX domain
	for _, d := range cfg.Domains {
		domains[d.UUID] = d.Name
		if sip := e.State.Created["sip_domain:"+d.UUID].Name; sip != "" {
			bySIP[strings.ToLower(sip)] = d.Name
		}
	}
	var out []Endpoint
	for _, x := range cfg.Extensions {
		if !x.Enabled || x.Virtual {
			continue
		}
		p := Endpoint{Extension: x.Extension, Domain: domains[x.DomainUUID],
			SIPDomain: e.State.Created["sip_domain:"+x.DomainUUID].Name, Status: EndpointNever}
		p.WasOnline = source[strings.ToLower(p.Name())] ||
			x.NumberAlias != "" && source[strings.ToLower(x.NumberAlias+"@"+p.Domain)] // xml_handler.reg_as_number_alias
		aor := strings.ToLower(x.Extension + "@" + p.SIPDomain)
		switch row, ok := seen[aor]; {
		case p.SIPDomain == "" || e.State.Created["credential:"+x.UUID].Sid == "":
			p.Status = EndpointNotMigrated
		case ok:
			p.Status = EndpointExpired
			if text(row, "status") == "registered" {
				p.Status = EndpointRegistered
			}
			p.UserAgent, p.LastSeen = text(row, "user_agent"), text(row, "last_registered")
			delete(seen, aor)
		}
		out = append(out, p)
	}
	// What is left on a migrated domain registers with a credential the
	// migration did not make.
	for _, row := range seen {
		sip := text(row, "domain")
		if name, ours := bySIP[strings.ToLower(sip)]; ours && text(row, "status") == "registered" {
			out = append(out, Endpoint{Extension: text(row, "username"), Domain: name, SIPDomain: sip, Status: EndpointRegistered,
				UserAgent: text(row, "user_agent"), LastSeen: text(row, "last_registered"), Unexpected: true})
		}
	}
	slices.SortStableFunc(out, func(a, b Endpoint) int {
		return strings.Compare(a.Domain+"\x00"+a.Extension, b.Domain+"\x00"+b.Extension)
	})
	return out, nil
}

// bareTotalLine is the footer FreeSWITCH's show command writes on its own
// when the table has 0 rows: show_callback emits the header only per returned
// row, so an empty result set prints just "\n0 total.\n".
var bareTotalLine = regexp.MustCompile(`^\d+ total\.$`)

// SourceRegistrations reads what `fs_cli -x "show registrations"` prints on
// the FusionPBX server: CSV with a header, and a total at the end. An empty
// registration table prints no header, only a bare total line, and yields an
// empty non-nil map. The keys are lower-case <extension>@<domain>.
func SourceRegistrations(r io.Reader) (map[string]bool, error) {
	var lines []string
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	start := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "reg_user,realm,") })
	if start < 0 {
		var nonEmpty []string
		for _, l := range lines {
			if t := strings.TrimSpace(l); t != "" {
				nonEmpty = append(nonEmpty, t)
			}
		}
		if len(nonEmpty) == 1 && bareTotalLine.MatchString(nonEmpty[0]) {
			return map[string]bool{}, nil
		}
		return nil, errors.New("no `reg_user,realm,…` header: expected the output of fs_cli -x \"show registrations\"")
	}
	out := map[string]bool{}
	for _, line := range lines[start+1:] {
		if strings.TrimSpace(line) == "" {
			break // the total follows
		}
		cr := csv.NewReader(strings.NewReader(line))
		cr.LazyQuotes = true
		f, err := cr.Read()
		if err != nil || len(f) < 2 {
			return nil, fmt.Errorf("unreadable registration line %q", line)
		}
		out[strings.ToLower(f[0]+"@"+f[1])] = true
	}
	return out, nil
}

// NotRegistered returns the required extensions that are not registered.
// Each is an extension number, or <extension>@<FusionPBX domain>; a bare
// number means that extension in every domain that has it. One that does
// not exist is an error.
func NotRegistered(endpoints []Endpoint, required []string) ([]string, error) {
	var missing []string
	for _, want := range required {
		found := false
		for _, p := range endpoints {
			if p.Unexpected || !strings.EqualFold(want, p.Extension) && !strings.EqualFold(want, p.Name()) {
				continue
			}
			found = true
			if p.Status != EndpointRegistered && !slices.Contains(missing, p.Name()) {
				missing = append(missing, p.Name())
			}
		}
		if !found {
			return nil, fmt.Errorf("required extension %q is not in the migrated configuration", want)
		}
	}
	return missing, nil
}
