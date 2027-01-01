package devices

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

var updateGolden = flag.Bool("update", false, "rewrite golden files from current output")

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return append(b, '\n')
}

func checkGolden(t *testing.T, path string, got []byte) {
	t.Helper()
	if *updateGolden {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatalf("write golden %s: %v", path, err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden %s: %v", path, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("golden mismatch %s:\n--- got ---\n%s\n--- want ---\n%s", path, got, want)
	}
}

func loadFixtureIR(t *testing.T) *model.Config {
	t.Helper()
	raw, err := os.ReadFile("testdata/fixture_ir.json")
	if err != nil {
		t.Fatalf("read fixture IR: %v", err)
	}
	var cfg model.Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("decode fixture IR: %v", err)
	}
	return &cfg
}

func TestEmbeddedCatalogue(t *testing.T) {
	cat, err := loadCatalogue()
	if err != nil {
		t.Fatalf("loadCatalogue: %v", err)
	}
	if len(cat.meta.SourceCommit) != 40 || len(cat.meta.ManifestSHA256) != 64 {
		t.Fatalf("catalogue provenance not pinned: %+v", cat.meta.SourceCommit)
	}
	if len(cat.models) != 388 || len(cat.disabled) != 7 || len(cat.settings) == 0 || len(cat.meta.LegacyTargets) != 11 {
		t.Fatalf("unexpected catalogue counts: models=%d disabled=%d settings=%d legacy=%d",
			len(cat.models), len(cat.disabled), len(cat.settings), len(cat.meta.LegacyTargets))
	}
	if !cat.supportedModel("yealink/t54w") || cat.supportedModel("atcom/ag198") || cat.supportedModel("yealink/t29p") {
		t.Fatal("supportedModel misclassified model IDs")
	}
	for _, want := range []string{"device_label", "location"} {
		if !cat.settings[want] {
			t.Fatalf("expected setting %q allowed", want)
		}
	}
	if cat.settings["device_description"] || cat.settings["line1_display_name"] {
		t.Fatal("settings expected disallowed are present")
	}

	if _, err := parseCatalogue([]byte(`{"broken`)); err == nil {
		t.Fatal("malformed JSON accepted")
	}
	if _, err := parseCatalogue([]byte(`{}`)); err == nil {
		t.Fatal("incomplete catalogue accepted")
	}
	bad := catalogueFile{
		SourceCommit: "abc", ManifestSHA256: "def",
		Models: []string{"a/b"}, DisabledModels: map[string]string{"z/z": "why"}, AllowedSettings: []string{"location"},
	}
	rawBad, err := json.Marshal(bad)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseCatalogue(rawBad); err == nil {
		t.Fatal("disabled model outside model list accepted")
	}
}

func TestDefaultSubstitutionsAreSupportedModels(t *testing.T) {
	cat, err := loadCatalogue()
	if err != nil {
		t.Fatal(err)
	}
	for from, to := range defaultSubstitutions {
		if to == "" {
			continue
		}
		if !cat.supportedModel(to) {
			t.Errorf("default substitution %q -> %q is not a renderable catalogue model", from, to)
		}
	}
	// Non-substituted mappings must also match the target's disabled models list.
	for disabled := range cat.meta.DisabledModels {
		if _, ok := defaultSubstitutions[disabled]; !ok {
			t.Errorf("disabled model %q has no default substitution entry", disabled)
		}
	}
}

func TestTranslateFixtureGolden(t *testing.T) {
	cfg := loadFixtureIR(t)
	doc, err := Translate(cfg, Options{})
	if err != nil {
		t.Fatalf("Translate: %v", err)
	}
	checkGolden(t, "testdata/import_document.golden.json", mustJSON(t, doc))

	// Deterministic under input permutation: reverse slices and re-run.
	for i, j := 0, len(cfg.Devices)-1; i < j; i, j = i+1, j-1 {
		cfg.Devices[i], cfg.Devices[j] = cfg.Devices[j], cfg.Devices[i]
	}
	for i := range cfg.Devices {
		l := cfg.Devices[i].Lines
		for a, b := 0, len(l)-1; a < b; a, b = a+1, b-1 {
			l[a], l[b] = l[b], l[a]
		}
		k := cfg.Devices[i].Keys
		for a, b := 0, len(k)-1; a < b; a, b = a+1, b-1 {
			k[a], k[b] = k[b], k[a]
		}
	}
	doc2, err := Translate(cfg, Options{})
	if err != nil {
		t.Fatalf("Translate reversed: %v", err)
	}
	if !bytes.Equal(mustJSON(t, doc), mustJSON(t, doc2)) {
		t.Fatal("Translate output changed when device/line/key input order reversed")
	}

	// Build target import payload via a deterministic ledger-like resolver.
	resolver := func(extUUID string) (string, string, bool) {
		if extUUID == "ext-1003" {
			return "", "", false // e.g. ext-1003 skipped by map (weak password)
		}
		byExt := map[string]string{"ext-1001": "1001", "ext-1002": "1002"}
		user, ok := byExt[extUUID]
		if !ok {
			return "", "", false
		}
		return "SD-dom1", "CR-" + user, true
	}
	payload, pFindings := BuildImportPayload(doc, resolver)
	checkGolden(t, "testdata/import_payload.golden.json", mustJSON(t, map[string]any{
		"payload":  payload,
		"findings": pFindings,
	}))
	assertTargetSchemaCompatible(t, payload)
}

// assertTargetSchemaCompatible decodes payload using DisallowUnknownFields
// against mirrors of target machineDeviceInput / machineLineInput / machineKeyInput
// from VoiceML Apps' provisioning_api.go, proving no internal field leaks.
func assertTargetSchemaCompatible(t *testing.T, payload ImportPayload) {
	t.Helper()
	type mirrorLine struct {
		Number          int    `json:"number"`
		DomainSID       string `json:"domain_sid"`
		CredentialSID   string `json:"credential_sid"`
		UserID          string `json:"user_id"`
		AuthID          string `json:"auth_id"`
		DisplayName     string `json:"display_name"`
		Label           string `json:"label"`
		ServerAddress   string `json:"server_address"`
		Transport       string `json:"transport"`
		Port            string `json:"port"`
		RegisterExpires string `json:"register_expires"`
		SharedLine      string `json:"shared_line"`
		Enabled         *bool  `json:"enabled"`
		LineKeys        string `json:"line_keys"`
	}
	type mirrorKey struct {
		ID        string `json:"id"`
		Category  string `json:"category"`
		Vendor    string `json:"vendor"`
		Type      string `json:"type"`
		Subtype   string `json:"subtype"`
		Line      string `json:"line"`
		Value     string `json:"value"`
		Extension string `json:"extension"`
		Protected string `json:"protected"`
		Label     string `json:"label"`
		Icon      string `json:"icon"`
	}
	type mirrorDevice struct {
		MAC             string          `json:"mac"`
		TemplateID      string          `json:"template_id"`
		DomainSID       string          `json:"domain_sid"`
		CredentialSID   string          `json:"credential_sid"`
		AllowedCIDRs    json.RawMessage `json:"allowed_cidrs"`
		Enabled         *bool           `json:"enabled"`
		AdditionalLines json.RawMessage `json:"additional_lines"`
		Keys            json.RawMessage `json:"keys"`
		Settings        json.RawMessage `json:"settings"`
	}

	type mirrorExtension struct {
		DomainSID string  `json:"domain_sid"`
		Username  string  `json:"username"`
		Name      *string `json:"name"`
		Hidden    *bool   `json:"hidden"`
	}
	type mirrorPhoneBook struct {
		DomainSID string `json:"domain_sid"`
		Enabled   *bool  `json:"enabled"`
	}

	raw := mustJSON(t, payload)
	var envelope struct {
		Devices    json.RawMessage `json:"devices"`
		Extensions json.RawMessage `json:"extensions"`
		PhoneBooks json.RawMessage `json:"phone_books"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&envelope); err != nil {
		t.Fatalf("envelope strict decode: %v", err)
	}
	if len(envelope.Extensions) > 0 {
		var rawExtensions []json.RawMessage
		if err := json.Unmarshal(envelope.Extensions, &rawExtensions); err != nil {
			t.Fatalf("extension items: %v", err)
		}
		for i, itemRaw := range rawExtensions {
			var me mirrorExtension
			ed := json.NewDecoder(bytes.NewReader(itemRaw))
			ed.DisallowUnknownFields()
			if err := ed.Decode(&me); err != nil {
				t.Fatalf("extension %d strict decode: %v", i, err)
			}
			if me.DomainSID == "" || me.Username == "" {
				t.Fatalf("extension %d missing SID or username", i)
			}
		}
	}
	if len(envelope.PhoneBooks) > 0 {
		var rawBooks []json.RawMessage
		if err := json.Unmarshal(envelope.PhoneBooks, &rawBooks); err != nil {
			t.Fatalf("phone book items: %v", err)
		}
		for i, itemRaw := range rawBooks {
			var mp mirrorPhoneBook
			pd := json.NewDecoder(bytes.NewReader(itemRaw))
			pd.DisallowUnknownFields()
			if err := pd.Decode(&mp); err != nil {
				t.Fatalf("phone book %d strict decode: %v", i, err)
			}
			if mp.DomainSID == "" || mp.Enabled == nil {
				t.Fatalf("phone book %d missing SID or enabled", i)
			}
		}
	}
	var items []json.RawMessage
	if err := json.Unmarshal(envelope.Devices, &items); err != nil {
		t.Fatalf("devices items: %v", err)
	}
	for i, itemRaw := range items {
		var md mirrorDevice
		d := json.NewDecoder(bytes.NewReader(itemRaw))
		d.DisallowUnknownFields()
		if err := d.Decode(&md); err != nil {
			t.Fatalf("device %d strict decode: %v", i, err)
		}
		if md.DomainSID == "" || md.CredentialSID == "" || md.Enabled == nil {
			t.Fatalf("device %d missing required target bindings", i)
		}
		var rawLines []json.RawMessage
		if err := json.Unmarshal(md.AdditionalLines, &rawLines); err != nil {
			t.Fatalf("device %d additional_lines array: %v", i, err)
		}
		for j, lineRaw := range rawLines {
			var ml mirrorLine
			ld := json.NewDecoder(bytes.NewReader(lineRaw))
			ld.DisallowUnknownFields()
			if err := ld.Decode(&ml); err != nil {
				t.Fatalf("device %d line %d strict decode: %v", i, j, err)
			}
			if ml.DomainSID == "" || ml.CredentialSID == "" {
				t.Fatalf("device %d line %d missing SIDs", i, j)
			}
		}
		var rawKeys map[string][]json.RawMessage
		if err := json.Unmarshal(md.Keys, &rawKeys); err != nil {
			t.Fatalf("device %d keys object: %v", i, err)
		}
		for cat, entries := range rawKeys {
			for j, kRaw := range entries {
				var mk mirrorKey
				kd := json.NewDecoder(bytes.NewReader(kRaw))
				kd.DisallowUnknownFields()
				if err := kd.Decode(&mk); err != nil {
					t.Fatalf("device %d key %s/%d strict decode: %v", i, cat, j, err)
				}
			}
		}
		var settings map[string]any
		if err := json.Unmarshal(md.Settings, &settings); err != nil || settings == nil {
			t.Fatalf("device %d settings decode: %v", i, err)
		}
	}
}

func hasFinding(doc Document, kind, ref string) bool {
	for _, f := range doc.Findings {
		if f.Kind == kind && (ref == "" || f.Ref == ref) {
			return true
		}
	}
	return false
}

func baseDevice(mac, templateID string) model.Device {
	return model.Device{
		UUID: "d-" + mac, MAC: mac, Template: templateID, Enabled: true, DomainUUID: "dom-1",
		Lines: []model.DeviceLine{{LineNumber: "1", ExtensionUUID: "ext-1", Extension: "1001", Enabled: true}},
	}
}

func singleIR(d model.Device) *model.Config {
	return &model.Config{
		Extensions: []model.Extension{{UUID: "ext-1", DomainUUID: "dom-1", Extension: "1001", Enabled: true}},
		Devices:    []model.Device{d},
	}
}

func TestMACAndExtensionResolution(t *testing.T) {
	if _, err := Translate(nil, Options{}); err == nil {
		t.Fatal("nil config accepted")
	}
	empty, err := Translate(&model.Config{}, Options{})
	if err != nil || empty.Devices == nil || len(empty.Devices) != 0 {
		t.Fatalf("empty IR = %+v err %v", empty, err)
	}

	for _, tc := range []struct {
		in   string
		want string
		ok   bool
	}{
		{"00:15:65:AA:BB:01", "001565aabb01", true},
		{"0015.65aa.bb01", "001565aabb01", true},
		{" 00-15-65-AA-BB-01 ", "001565aabb01", true},
		{"001565aabb0", "", false},
		{"zz1565aabb01", "", false},
		{"", "", false},
	} {
		got, ok := normalizeMAC(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("normalizeMAC(%q) = %q %v, want %q %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}

	// Fallback without line 1 row: UserUUID in same domain.
	d := baseDevice("001565aabb01", "yealink/t54w")
	d.Lines = nil
	d.UserUUID = "ext-1"
	doc, err := Translate(singleIR(d), Options{})
	if err != nil || len(doc.Devices) != 1 || doc.Devices[0].ExtensionUUID != "ext-1" || !hasFinding(doc, "line1_missing_row", "1") {
		t.Fatalf("UserUUID fallback failed: %+v err %v", doc, err)
	}

	// Fallback by Username when UserUUID points cross-domain.
	d.UserUUID = "ext-other-domain"
	d.Username = "1001"
	ir := singleIR(d)
	ir.Extensions = append(ir.Extensions, model.Extension{UUID: "ext-other-domain", DomainUUID: "dom-2", Extension: "2001"})
	doc, err = Translate(ir, Options{})
	if err != nil || len(doc.Devices) != 1 || doc.Devices[0].ExtensionUUID != "ext-1" {
		t.Fatalf("Username fallback failed: %+v err %v", doc, err)
	}

	// Line 1 ExtensionUUID from another domain falls back to line UserID in same domain.
	d = baseDevice("001565aabb01", "yealink/t54w")
	d.Lines[0].ExtensionUUID = "ext-other-domain"
	d.Lines[0].UserID = "1001"
	ir = singleIR(d)
	ir.Extensions = append(ir.Extensions, model.Extension{UUID: "ext-other-domain", DomainUUID: "dom-2", Extension: "2001"})
	doc, err = Translate(ir, Options{})
	if err != nil || len(doc.Devices) != 1 || doc.Devices[0].ExtensionUUID != "ext-1" {
		t.Fatalf("line UserID domain-scoped fallback failed: %+v", doc)
	}

	// An explicit line 1 with an unresolved or cross-domain UserID must not
	// fall back to the device user: the device is omitted with missing_extension.
	d = baseDevice("001565aabb01", "yealink/t54w")
	d.UserUUID = "ext-1"
	d.Lines[0].ExtensionUUID = ""
	d.Lines[0].UserID = "9999"
	doc, err = Translate(singleIR(d), Options{})
	if err != nil || len(doc.Devices) != 0 || len(doc.Findings) == 0 || !hasFinding(doc, "missing_extension", "1") {
		t.Fatalf("invalid explicit line 1 must omit device: %+v err %v", doc, err)
	}

	d.Lines[0].UserID = "2001"
	ir = singleIR(d)
	ir.Extensions = append(ir.Extensions, model.Extension{UUID: "ext-other-domain", DomainUUID: "dom-2", Extension: "2001"})
	doc, err = Translate(ir, Options{})
	if err != nil || len(doc.Devices) != 0 || !hasFinding(doc, "missing_extension", "1") {
		t.Fatalf("cross-domain explicit line 1 must omit device: %+v err %v", doc, err)
	}

	// Without a line 1 row the device user still provides the fallback extension.
	d = baseDevice("001565aabb01", "yealink/t54w")
	d.Lines = nil
	d.UserUUID = "ext-1"
	doc, err = Translate(singleIR(d), Options{})
	if err != nil || len(doc.Devices) != 1 || doc.Devices[0].ExtensionUUID != "ext-1" || !hasFinding(doc, "line1_missing_row", "1") {
		t.Fatalf("no-line-row fallback failed: %+v err %v", doc, err)
	}

	// Duplicate line 1 rows and invalid line numbers reported.
	d = baseDevice("001565aabb01", "yealink/t54w")
	d.Lines = append(d.Lines,
		model.DeviceLine{LineNumber: "1", ExtensionUUID: "ext-1", Enabled: true},
		model.DeviceLine{LineNumber: "abc", Enabled: true},
		model.DeviceLine{LineNumber: "0", Enabled: true},
		model.DeviceLine{LineNumber: "-2", Enabled: true},
	)
	doc, err = Translate(singleIR(d), Options{})
	if err != nil || len(doc.Devices) != 1 || !hasFinding(doc, "duplicate_line_number", "1") || !hasFinding(doc, "invalid_line_number", "abc") ||
		!hasFinding(doc, "invalid_line_number", "0") || !hasFinding(doc, "invalid_line_number", "-2") {
		t.Fatalf("line number validation findings missing: %+v", doc.Findings)
	}
}

func TestLineOneAndAdditionalLineRules(t *testing.T) {
	// Default line 1 values produce no override finding; additional lines sorted and defaulted.
	d := baseDevice("001565aabb01", "yealink/t54w")
	d.Lines = []model.DeviceLine{
		{LineNumber: "4", ExtensionUUID: "ext-1", Extension: "1001", UserID: "ext-1", SIPPort: "5060", Enabled: true},
		{LineNumber: "1", ExtensionUUID: "ext-1", Extension: "1001", DisplayName: "1001", SIPTransport: "TCP", SIPPort: "5060", Enabled: true},
		{LineNumber: "2", ExtensionUUID: "ext-1", Extension: "1001", SharedLine: "shared", Enabled: true, SIPTransport: "tls", SIPPort: "5061", OutboundProxyPrimary: "p.example"},
		{LineNumber: "2", ExtensionUUID: "ext-1", Enabled: true}, // duplicate line 2
	}
	doc, err := Translate(singleIR(d), Options{})
	if err != nil || len(doc.Devices) != 1 {
		t.Fatalf("translate failed: %v", err)
	}
	rec := doc.Devices[0]
	if hasFinding(doc, "line_port_defaulted", "4") {
		t.Errorf("FusionPBX's default port reported: %+v", doc.Findings)
	}
	if hasFinding(doc, "line1_override", "1") {
		t.Fatalf("default line 1 flagged as override: %+v", doc.Findings)
	}
	d.Lines[1].SIPPort = "7060"
	doc, err = Translate(singleIR(d), Options{})
	if err != nil || hasFinding(doc, "line1_override", "1") {
		t.Fatalf("line 1 with the target port 7060 flagged as override: %v %+v", err, doc.Findings)
	}
	if len(rec.AdditionalLines) != 2 || rec.AdditionalLines[0].Number != 2 || rec.AdditionalLines[1].Number != 4 {
		t.Fatalf("additional lines order/count = %+v", rec.AdditionalLines)
	}
	l2 := rec.AdditionalLines[0]
	if !l2.Enabled || l2.SharedLine != "shared" || l2.Transport != "" || l2.Port != "7060" || l2.UserID != "1001" || !hasFinding(doc, "duplicate_line_number", "2") ||
		!hasFinding(doc, "line_transport_defaulted", "2") || !hasFinding(doc, "line_port_defaulted", "2") || !hasFinding(doc, "line_proxy_dropped", "2") {
		t.Fatalf("line 2 translation = %+v findings %+v", l2, doc.Findings)
	}

	// Operator overrides applied to additional lines, silencing default notes when they match.
	d.Lines = []model.DeviceLine{
		{LineNumber: "1", ExtensionUUID: "ext-1", Extension: "1001", Enabled: true},
		{LineNumber: "2", ExtensionUUID: "ext-1", Extension: "1001", SIPTransport: "tls", SIPPort: "5061", Enabled: true},
	}
	doc, err = Translate(singleIR(d), Options{Transport: "tls", Port: "5061"})
	if err != nil {
		t.Fatal(err)
	}
	al := doc.Devices[0].AdditionalLines[0]
	if al.Transport != "tls" || al.Port != "5061" || hasFinding(doc, "line_transport_defaulted", "2") || hasFinding(doc, "line_port_defaulted", "2") {
		t.Fatalf("override transport/port not applied cleanly: %+v %+v", al, doc.Findings)
	}

	// TLS additional lines default to the edge's TLS port 7061; an explicit
	// --line-port still wins.
	d.Lines = []model.DeviceLine{
		{LineNumber: "1", ExtensionUUID: "ext-1", Extension: "1001", Enabled: true},
		{LineNumber: "2", ExtensionUUID: "ext-1", Extension: "1001", Enabled: true},
	}
	doc, err = Translate(singleIR(d), Options{Transport: "tls"})
	if err != nil {
		t.Fatal(err)
	}
	if al := doc.Devices[0].AdditionalLines[0]; al.Transport != "tls" || al.Port != "7061" {
		t.Fatalf("tls default port not 7061: %+v", al)
	}
	doc, err = Translate(singleIR(d), Options{Transport: "tls", Port: "5061"})
	if err != nil {
		t.Fatal(err)
	}
	if al := doc.Devices[0].AdditionalLines[0]; al.Port != "5061" {
		t.Fatalf("explicit port override not applied: %+v", al)
	}

	// Line 1 overrides all reported (including disabled flag and secondary proxy).
	d.Lines[0] = model.DeviceLine{
		LineNumber: "1", ExtensionUUID: "ext-1", Extension: "1001", DisplayName: "Reception Desk",
		SIPTransport: "udp", SIPPort: "5070", OutboundProxySecondary: "sec.example", Enabled: false,
	}
	doc, err = Translate(singleIR(d), Options{})
	if err != nil || !hasFinding(doc, "line1_override", "1") {
		t.Fatalf("line 1 override missing: %+v", doc.Findings)
	}
	for _, f := range doc.Findings {
		if f.Kind == "line1_override" {
			for _, part := range []string{"display_name", "sip_transport", `sip_port="5070" (target uses 7060)`, "outbound_proxy", "disabled"} {
				if !strings.Contains(f.Message, part) {
					t.Errorf("override message missing %s: %s", part, f.Message)
				}
			}
		}
	}

	// Line 256 KiB cap skips the oversized line and keeps a following small line.
	d = baseDevice("001565aabb01", "yealink/t54w")
	d.Lines = append(d.Lines,
		model.DeviceLine{LineNumber: "2", ExtensionUUID: "ext-1", Extension: "1001", Label: strings.Repeat("x", maxLinesBytes+10), Enabled: true},
		model.DeviceLine{LineNumber: "3", ExtensionUUID: "ext-1", Extension: "1001", Label: "ok", Enabled: true},
	)
	doc, err = Translate(singleIR(d), Options{})
	if err != nil || len(doc.Devices[0].AdditionalLines) != 1 || doc.Devices[0].AdditionalLines[0].Number != 3 || !hasFinding(doc, "line_payload_too_large", "2") {
		t.Fatalf("line size cap not enforced: lines %+v", doc.Devices[0].AdditionalLines)
	}
}

// A line that registers in another domain is that domain's extension, and never
// the same number of the phone's own.
func TestLineOfAnotherDomain(t *testing.T) {
	theirs := model.Extension{UUID: "ext-2", DomainUUID: "dom-2", Extension: "1001"}
	line := func(number string) model.DeviceLine {
		return model.DeviceLine{LineNumber: number, UserID: "1001", DomainUUID: "dom-2", ExtensionUUID: "ext-2", Enabled: true}
	}
	translate := func(change func(*model.Device), extensions ...model.Extension) Document {
		d := baseDevice("001565aabb01", "yealink/t54w")
		change(&d)
		cfg := singleIR(d)
		cfg.Extensions = append(cfg.Extensions, extensions...)
		doc, err := Translate(cfg, Options{})
		if err != nil {
			t.Fatal(err)
		}
		return doc
	}
	second := func(d *model.Device) { d.Lines = append(d.Lines, line("2")) }
	first := func(d *model.Device) { d.Lines = []model.DeviceLine{line("1")} }

	doc := translate(second, theirs)
	if len(doc.Devices) != 1 || doc.Devices[0].ExtensionUUID != "ext-1" || len(doc.Devices[0].AdditionalLines) != 1 ||
		doc.Devices[0].AdditionalLines[0].ExtensionUUID != "ext-2" || hasFinding(doc, "line1_other_domain", "") {
		t.Errorf("line 2: %+v", doc)
	}
	doc = translate(first, theirs)
	if len(doc.Devices) != 1 || doc.Devices[0].ExtensionUUID != "ext-2" || !hasFinding(doc, "line1_other_domain", "1") {
		t.Errorf("line 1: %+v", doc)
	}

	// model --domain left the other domain out.
	doc = translate(second)
	if len(doc.Devices) != 1 || len(doc.Devices[0].AdditionalLines) != 0 || !hasFinding(doc, "line_missing_extension", "2") {
		t.Errorf("line 2 without its domain: %+v", doc)
	}
	if doc = translate(first); len(doc.Devices) != 0 || !hasFinding(doc, "missing_extension", "1") {
		t.Errorf("line 1 without its domain: %+v", doc)
	}
}

func TestTemplateAndSubstitutionMatrix(t *testing.T) {
	cases := []struct {
		name    string
		tmpl    string
		opts    Options
		wantTID string // "" means omitted from Devices
		kind    string // expected finding kind when non-empty
	}{
		{"verbatim", "yealink/t54w", Options{}, "yealink/t54w", ""},
		{"case-sensitive mismatch", "Yealink/T54W", Options{}, "", "template_unmapped"},
		{"empty template", "", Options{}, "", "template_unmapped"},
		{"disabled default substitution", "polycom/4.x", Options{}, "polycom/vvx450", "template_substituted"},
		{"gxv3380 default", "grandstream/gxv3380", Options{}, "grandstream/gxv3370", "template_substituted"},
		{"spa192 default", "cisco/spa192", Options{}, "cisco/spa191", "template_substituted"},
		{"ht814 default", "grandstream/ht814", Options{}, "grandstream/ht8x1", "template_substituted"},
		{"utg200b default", "panasonic/utg200b", Options{}, "panasonic/ut136", "template_substituted"},
		{"utg300b default", "panasonic/utg300b", Options{}, "panasonic/ut136", "template_substituted"},
		{"t29p alias default", "yealink/t29p", Options{}, "yealink/t29g", "template_substituted"},
		{"t41g alias default", "yealink/t41g", Options{}, "yealink/t41s", "template_substituted"},
		{"snom370 alias default", "snom/370", Options{}, "snom/3xx", "template_substituted"},
		{"spa302d alias default", "cisco/spa302d", Options{}, "cisco/spa303", "template_substituted"},
		{"atcom no default target", "atcom/ag198", Options{}, "", "template_disabled"},
		{"konftel no default target", "konftel/kt300ip", Options{}, "", "template_unmapped"},
		{"disable defaults on spa192", "cisco/spa192", Options{DisableDefaultSubstitutions: true}, "", "template_disabled"},
		{"disable defaults on atcom", "atcom/ag198", Options{DisableDefaultSubstitutions: true}, "", "template_disabled"},
		{"explicit empty blocks default", "polycom/4.x", Options{Substitutions: map[string]string{"polycom/4.x": ""}}, "", "template_disabled"},
		{"operator overrides default", "polycom/4.x", Options{Substitutions: map[string]string{"polycom/4.x": "polycom/vvx250"}}, "polycom/vvx250", "template_substituted"},
		{"operator overrides on top of supported", "yealink/t54w", Options{Substitutions: map[string]string{"yealink/t54w": "yealink/t43u"}}, "yealink/t43u", "template_substituted"},
		{"operator supplies atcom choice", "atcom/ag198", Options{Substitutions: map[string]string{"atcom/ag198": "yealink/t54w"}}, "yealink/t54w", "template_substituted"},
		{"operator target unknown", "polycom/4.x", Options{Substitutions: map[string]string{"polycom/4.x": "acme/bogus"}}, "", "template_substitution_invalid"},
		{"operator target disabled", "polycom/4.x", Options{Substitutions: map[string]string{"polycom/4.x": "atcom/ag198"}}, "", "template_substitution_invalid"},
		{"legacy format reported with hint", "yealink-cfg", Options{}, "", "template_unmapped"},
		{"legacy explicit fallback", "yealink-cfg", Options{Substitutions: map[string]string{"yealink-cfg": "yealink/t54w"}}, "yealink/t54w", "template_substituted"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := baseDevice("001565aabb01", tc.tmpl)
			doc, err := Translate(singleIR(d), tc.opts)
			if err != nil {
				t.Fatalf("Translate: %v", err)
			}
			if tc.wantTID == "" {
				if len(doc.Devices) != 0 {
					t.Fatalf("expected device omitted, got %+v", doc.Devices)
				}
			} else {
				if len(doc.Devices) != 1 || doc.Devices[0].TemplateID != tc.wantTID {
					t.Fatalf("expected template %q, got %+v", tc.wantTID, doc.Devices)
				}
			}
			if tc.kind != "" && !hasFinding(doc, tc.kind, "") {
				t.Fatalf("expected finding kind %q, got %+v", tc.kind, doc.Findings)
			}
			if tc.tmpl == "yealink-cfg" && tc.opts.Substitutions == nil {
				foundHint := false
				for _, f := range doc.Findings {
					if strings.Contains(f.Message, "yealink/t54w") {
						foundHint = true
					}
				}
				if !foundHint {
					t.Fatal("legacy template finding lacks documented fallback hint")
				}
			}
		})
	}
}

func TestProfileKeyAndSettingRules(t *testing.T) {
	// Valid profile flattening + device precedence + foreign vendor filtering + Escene exception.
	d := baseDevice("001565aabb01", "yealink/t54w")
	d.ProfileUUID = "prof-1"
	d.Keys = []model.DeviceKey{
		{ID: "1", Category: "line", Value: "device-wins", Vendor: "yealink"},
		{ID: "20", Category: "bogus", Value: "x"},
		{ID: "21", Category: "memory", Value: "x", Label: "bad\x00label"},
	}
	d.Settings = []model.DeviceSetting{
		{Name: "device_label", Value: "Device Wins Label", Enabled: true},
		{Category: "location", Value: "Via Category", Enabled: true}, // device overrides via Category fallback
		{Name: "time_zone", Enabled: false},                          // a disabled row is not selected, so the profile value stays
	}
	prof := model.DeviceProfile{
		UUID: "prof-1", DomainUUID: "dom-1", Enabled: true,
		Keys: []model.DeviceKey{
			{ID: "1", Category: "line", Value: "profile-loses"},
			{ID: "2", Category: "line", Value: "profile-kept"},
		},
		Settings: []model.DeviceSetting{
			{Name: "device_label", Value: "Profile Label", Enabled: true},
			{Name: "location", Value: "Profile Location", Enabled: true},
			{Subcategory: "admin_name", Value: "adminFromSubcat", Enabled: true},
			{Name: "time_zone", Value: "America/New_York", Enabled: true},
			{Name: "ntp_server_primary", Value: "0.pool.ntp.org", Enabled: false},
		},
	}
	ir := singleIR(d)
	ir.DeviceProfiles = []model.DeviceProfile{prof}
	doc, err := Translate(ir, Options{})
	if err != nil || len(doc.Devices) != 1 {
		t.Fatalf("Translate failed: %v", err)
	}
	rec := doc.Devices[0]
	var lineVals []string
	for _, k := range rec.Keys["line"] {
		lineVals = append(lineVals, k.ID+":"+k.Value)
	}
	if len(lineVals) != 2 || lineVals[0] != "1:device-wins" || lineVals[1] != "2:profile-kept" {
		t.Fatalf("key merge precedence wrong: %v", lineVals)
	}
	if rec.Settings["device_label"] != "Device Wins Label" || rec.Settings["location"] != "Via Category" || rec.Settings["admin_name"] != "adminFromSubcat" {
		t.Fatalf("settings merge wrong: %+v", rec.Settings)
	}
	if rec.Settings["time_zone"] != "America/New_York" {
		t.Fatal("a disabled device setting hid the profile's")
	}
	if rec.Settings["ntp_server_primary"] != nil {
		t.Fatal("disabled profile setting applied")
	}
	if !hasFinding(doc, "key_dropped", "bogus/20") || !hasFinding(doc, "key_dropped", "memory/21") ||
		!hasFinding(doc, "setting_dropped", "time_zone") || !hasFinding(doc, "setting_dropped", "ntp_server_primary") {
		t.Fatalf("expected dropped key/setting findings: %+v", doc.Findings)
	}

	// Escene programmable allowed; other foreign vendor dropped; all key ID orderings and control chars.
	d2 := baseDevice("001565aabb02", "escene/e3xx")
	d2.Keys = []model.DeviceKey{
		{ID: "10", Category: "memory", Vendor: "escene programmable"},
		{ID: "2", Category: "memory", Vendor: ""},
		{ID: "1", Category: "memory", Vendor: "ESCENE"},
		{ID: "01", Category: "memory", Vendor: "escene"},
		{ID: "a", Category: "memory", Vendor: "snom"},
	}
	d2.Settings = []model.DeviceSetting{{Subcategory: "location", Value: "Room {1}", Enabled: true}, {Category: "nope_setting", Value: "x", Enabled: true}}
	ir2 := singleIR(d2)
	ir2.Extensions = append(ir2.Extensions, model.Extension{UUID: "ext-escene", DomainUUID: "dom-1", Extension: "1009"})
	doc2, err := Translate(ir2, Options{})
	if err != nil || len(doc2.Devices) != 1 {
		t.Fatalf("escene translate: %v", err)
	}
	r2 := doc2.Devices[0]
	gotIDs := []string{}
	for _, k := range r2.Keys["memory"] {
		gotIDs = append(gotIDs, k.ID)
	}
	// "01" < "1" < "2" < "10" under numeric-then-string tie-break.
	if strings.Join(gotIDs, ",") != "01,1,2,10" {
		t.Fatalf("key ID sort = %v", gotIDs)
	}
	if len(r2.Settings) != 0 || !hasFinding(doc2, "foreign_vendor_key", "memory/a") || !hasFinding(doc2, "setting_dropped", "location") {
		t.Fatalf("escene settings/keys filtering = settings %+v findings %+v", r2.Settings, doc2.Findings)
	}

	// Settings size cap and name length and depth checks; label fallback.
	d3 := baseDevice("001565aabb03", "yealink/t54w")
	d3.Label = "Label From Column"
	d3.Description = "   " // whitespace only -> no description finding
	d3.Settings = []model.DeviceSetting{
		{Name: "admin_name", Value: strings.Repeat("a", maxSettingsBytes), Enabled: true}, // big setting sorted first, dropped by size
		{Name: strings.Repeat("z", maxSettingName+1), Value: "x", Enabled: true},          // >160 name
		{Name: "location", Value: "Small Office", Enabled: true},
	}
	doc3, err := Translate(singleIR(d3), Options{})
	if err != nil || len(doc3.Devices) != 1 {
		t.Fatalf("d3 translate: %v", err)
	}
	s3 := doc3.Devices[0].Settings
	if _, bigKept := s3["admin_name"]; bigKept || s3["location"] != "Small Office" {
		t.Fatalf("64 KiB settings cap wrong: sizes %+v", len(s3))
	}
	if s3["device_label"] != "Label From Column" || hasFinding(doc3, "description_dropped", "") {
		t.Fatalf("label fallback or blank description finding wrong: %+v", doc3.Findings)
	}
	foundBig := false
	for _, f := range doc3.Findings {
		if f.Kind == "setting_dropped" && f.Ref == "admin_name" && strings.Contains(f.Message, "64 KiB") {
			foundBig = true
		}
	}
	if !foundBig {
		t.Fatal("oversize setting finding missing")
	}

	// checkSettingValue and jsonDepth direct cases.
	cat, err := loadCatalogue()
	if err != nil {
		t.Fatal(err)
	}
	if checkSettingValue("", "x", cat) == "" || checkSettingValue("location", "x{y", cat) == "" {
		t.Fatal("invalid name/brace value accepted")
	}
	nestMaps := func(n int) any {
		v := any("leaf")
		for i := 0; i < n; i++ {
			v = map[string]any{"k": v}
		}
		return v
	}
	nestSlices := func(n int) any {
		v := any("leaf")
		for i := 0; i < n; i++ {
			v = []any{v}
		}
		return v
	}
	if got := jsonDepth(nestMaps(8), 0); got != 8 {
		t.Fatalf("jsonDepth(nestMaps(8)) = %d, want 8", got)
	}
	if checkSettingValue("location", nestMaps(8), cat) != "" {
		t.Fatal("depth-8 map rejected, want accepted")
	}
	if checkSettingValue("location", nestMaps(9), cat) == "" || checkSettingValue("location", nestSlices(9), cat) == "" {
		t.Fatal("depth-9 nested value accepted, want rejected")
	}

	// A missing profile; the golden file has those of another domain and disabled ones.
	for _, profID := range []string{"missing-prof"} {
		dm := baseDevice("001565aabb04", "fanvil/x7c")
		dm.ProfileUUID = profID
		docM, _ := Translate(singleIR(dm), Options{})
		if !hasFinding(docM, "profile_missing", profID) || len(docM.Devices) != 1 {
			t.Fatalf("missing profile handling wrong: %+v", docM.Findings)
		}
	}
}

func TestKeyVendorAllowedAndHelpers(t *testing.T) {
	if !keyVendorAllowed("escene", "Escene Programmable") || keyVendorAllowed("yealink", "escene programmable") ||
		!keyVendorAllowed("yealink", " YEALINK ") || !keyVendorAllowed("yealink", " ") || keyVendorAllowed("yealink", "polycom") {
		t.Fatal("keyVendorAllowed matrix wrong")
	}
	if !allSafeText("a\tb\nc\rd") || allSafeText("a\x7fb") || allSafeText("a\x01b") {
		t.Fatal("allSafeText wrong")
	}
	if keyIDLess("10", "2") || !keyIDLess("2", "10") || !keyIDLess("01", "1") || !keyIDLess("a", "b") {
		t.Fatal("keyIDLess wrong")
	}
}

func TestBuildImportPayloadEdgeCases(t *testing.T) {
	doc := Document{
		Devices: []DeviceRecord{
			{MAC: "001565aabb01", DeviceUUID: "d1", ExtensionUUID: "ext-1", TemplateID: "yealink/t54w", Enabled: true,
				AdditionalLines: []AdditionalLine{
					{Number: 2, ExtensionUUID: "ext-2", Enabled: true},
					{Number: 3, ExtensionUUID: "ext-empty", Enabled: true},
					{Number: 4, ExtensionUUID: "ext-ok", Enabled: false},
				}},
			{MAC: "001565aabb02", DeviceUUID: "d2", ExtensionUUID: "ext-missing", TemplateID: "yealink/t54w"},
		},
	}
	resolver := func(id string) (string, string, bool) {
		switch id {
		case "ext-1", "ext-2":
			return "SD1", "CR" + id, true
		case "ext-ok":
			return "SD1", "", true // ok=true but empty credential SID
		default:
			return "", "", false
		}
	}
	payload, findings := BuildImportPayload(doc, resolver)
	if len(payload.Devices) != 1 || payload.Devices[0].MAC != "001565aabb01" {
		t.Fatalf("payload devices = %+v", payload.Devices)
	}
	d0 := payload.Devices[0]
	if len(d0.AdditionalLines) != 1 || d0.AdditionalLines[0].Number != 2 || d0.AdditionalLines[0].DomainSID != "SD1" ||
		d0.AdditionalLines[0].Enabled == nil || !*d0.AdditionalLines[0].Enabled {
		t.Fatalf("payload additional lines = %+v", d0.AdditionalLines)
	}
	if d0.Keys == nil || d0.Settings == nil || d0.AdditionalLines == nil {
		t.Fatal("payload collections must be non-nil")
	}
	// Expect 3 findings: line 3 unresolved, line 4 empty SID, device 2 unresolved.
	if len(findings) != 3 {
		t.Fatalf("expected 3 payload findings, got %+v", findings)
	}
	kinds := map[string]int{}
	for _, f := range findings {
		kinds[f.DeviceUUID+":"+f.Scope+":"+f.Ref]++
	}
	for _, key := range []string{"d1:line:3", "d1:line:4", "d2:device:ext-missing"} {
		if kinds[key] != 1 {
			t.Fatalf("expected finding %s once, got %+v", key, findings)
		}
	}

	// Nil resolver: all devices skipped with non-nil empty Devices slice.
	nilRes, nilFindings := BuildImportPayload(doc, nil)
	if nilRes.Devices == nil || len(nilRes.Devices) != 0 || len(nilFindings) != 2 {
		t.Fatalf("nil resolver result = %+v findings %+v", nilRes, nilFindings)
	}

	// Empty document produces empty non-nil payload and nil findings.
	emptyPayload, emptyFindings := BuildImportPayload(Document{}, resolver)
	if emptyPayload.Devices == nil || len(emptyPayload.Devices) != 0 || emptyFindings != nil {
		t.Fatalf("empty doc payload = %+v findings %+v", emptyPayload, emptyFindings)
	}
}

func TestPhoneBookEntriesAndSwitches(t *testing.T) {
	cfg := &model.Config{
		Domains: []model.Domain{
			{UUID: "dom-1", Name: "pbx.example.com", Settings: map[string]string{
				"global.provision/contact_extensions/boolean": "false",
				"provision/contact_extensions/boolean":        "0",
			}},
			{UUID: "dom-2", Name: "office.example.com", Settings: map[string]string{
				"provision/contact_extensions/boolean": "On",
			}},
			{UUID: "dom-3", Name: "branch.example.com"},
		},
		Extensions: []model.Extension{
			{UUID: "ext-1", DomainUUID: "dom-1", Extension: "1001", Enabled: true, DirectoryName: "Alice Smith", DirectoryVisible: true},
			{UUID: "ext-2", DomainUUID: "dom-1", Extension: "1002", Enabled: true, DirectoryName: "Bob", DirectoryVisible: false},
			{UUID: "ext-3", DomainUUID: "dom-1", Extension: "1003", Enabled: true, EffectiveCIDName: "  Carol  Jones  "},
			{UUID: "ext-4", DomainUUID: "dom-2", Extension: "2001", Enabled: true, DirectoryVisible: true},
			{UUID: "ext-5", DomainUUID: "dom-3", Extension: "3001", Enabled: true, DirectoryName: "Zed", DirectoryVisible: true},
			{UUID: "ext-virtual", DomainUUID: "dom-2", Extension: "2999", Enabled: true, Virtual: true},
			{UUID: "ext-off", DomainUUID: "dom-2", Extension: "2002", Enabled: false},
		},
	}
	doc, err := Translate(cfg, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Extensions) != 5 {
		t.Fatalf("extensions = %+v, want five enabled non-virtual entries", doc.Extensions)
	}
	byUser := map[string]ExtensionRecord{}
	for _, e := range doc.Extensions {
		byUser[e.Username] = e
	}
	if e := byUser["1001"]; e.Name != "Alice Smith" || e.Hidden {
		t.Errorf("1001 = %+v", e)
	}
	if e := byUser["1002"]; e.Name != "Bob" || !e.Hidden {
		t.Errorf("1002 = %+v", e)
	}
	if e := byUser["1003"]; e.Name != "Carol Jones" || !e.Hidden {
		t.Errorf("1003 fallback name/hidden = %+v", e)
	}
	if e := byUser["2001"]; e.Name != "" || e.Hidden {
		t.Errorf("2001 = %+v", e)
	}
	if _, ok := byUser["2999"]; ok {
		t.Error("virtual extension listed in phone book entries")
	}
	if _, ok := byUser["2002"]; ok {
		t.Error("disabled extension listed in phone book entries")
	}
	wantBooks := []PhoneBookRecord{
		{DomainUUID: "dom-1", Enabled: false},
		{DomainUUID: "dom-2", Enabled: true},
		{DomainUUID: "dom-3", Enabled: false}, // inherits the global default
	}
	if len(doc.PhoneBooks) != len(wantBooks) {
		t.Fatalf("phone books = %+v", doc.PhoneBooks)
	}
	for i, want := range wantBooks {
		if doc.PhoneBooks[i] != want {
			t.Errorf("phone book %d = %+v, want %+v", i, doc.PhoneBooks[i], want)
		}
	}

	resolver := func(id string) (string, string, bool) {
		switch id {
		case "ext-1", "ext-2":
			return "SD1", "CR-" + id, true
		case "ext-4":
			return "SD2", "CR-4", true
		case "ext-5":
			return "SD3", "CR-5", true
		default:
			return "", "", false
		}
	}
	payload, _ := BuildImportPayload(doc, resolver)
	if len(payload.Extensions) != 4 {
		t.Fatalf("payload extensions = %+v, want unresolved ext-3 omitted", payload.Extensions)
	}
	gotExt := map[string]ImportExtension{}
	for _, e := range payload.Extensions {
		gotExt[e.DomainSID+"/"+e.Username] = e
	}
	for key, want := range map[string]struct {
		name   string
		hidden bool
	}{
		"SD1/1001": {"Alice Smith", false},
		"SD1/1002": {"Bob", true},
		"SD2/2001": {"", false},
		"SD3/3001": {"Zed", false},
	} {
		got, ok := gotExt[key]
		if !ok || got.Name == nil || *got.Name != want.name || got.Hidden == nil || *got.Hidden != want.hidden {
			t.Errorf("payload extension %s = %+v, want name=%q hidden=%v", key, got, want.name, want.hidden)
		}
	}
	if len(payload.PhoneBooks) != 3 {
		t.Fatalf("payload phone books = %+v", payload.PhoneBooks)
	}
	for i, want := range []bool{false, true, false} {
		got := payload.PhoneBooks[i]
		if got.DomainSID != []string{"SD1", "SD2", "SD3"}[i] || got.Enabled == nil || *got.Enabled != want {
			t.Errorf("payload phone book %d = %+v, want enabled %v", i, got, want)
		}
	}

	// An IR made before DirectoryName existed still carries the name in Vars.
	old := &model.Config{
		Extensions: []model.Extension{{UUID: "ext-1", DomainUUID: "dom-1", Extension: "1001", Enabled: true,
			DirectoryVisible: true, Vars: map[string]string{"directory_full_name": "Legacy Name"}}},
	}
	oldDoc, err := Translate(old, Options{})
	if err != nil || len(oldDoc.Extensions) != 1 || oldDoc.Extensions[0].Name != "Legacy Name" {
		t.Fatalf("legacy IR extension = %+v, err %v", oldDoc.Extensions, err)
	}
}

func TestTranslateAlternateDevice(t *testing.T) {
	line := func(extension string) []model.DeviceLine {
		return []model.DeviceLine{{LineNumber: "1", UserID: extension, Enabled: true}}
	}
	phone := model.Device{UUID: "phone", MAC: "001565aabb01", Template: "yealink/t54w", Vendor: "yealink", Label: "Desk", Enabled: true,
		DomainUUID: "dom-1", ProfileUUID: "own", AlternateUUID: "lent", Lines: line("1001"),
		Keys: []model.DeviceKey{{ID: "1", Category: "line", Value: "1001"}}}
	lent := model.Device{UUID: "lent", MAC: "000000000000", Template: "yealink/t46s", Vendor: "yealink", Label: "Guest", Enabled: true,
		DomainUUID: "dom-1", ProfileUUID: "theirs", Lines: line("1002"),
		Keys: []model.DeviceKey{{ID: "1", Category: "line", Value: "1002"}}}
	profile := func(uuid, location string, enabled bool) model.DeviceProfile {
		return model.DeviceProfile{UUID: uuid, DomainUUID: "dom-1", Enabled: enabled,
			Settings: []model.DeviceSetting{{Name: "location", Value: location, Enabled: true}}}
	}
	for name, tc := range map[string]struct {
		change                     func(phone, lent *model.Device)
		extension, template, label string
		location, finding          string
		enabled                    bool
	}{
		// Same vendor, enabled alternate: provision.php:791-792 uses the alternate's device_template.
		"enabled": {nil, "ext-1002", "yealink/t46s", "Guest", "theirs", "alternate_applied", true},
		// Disabled alternate: lines/keys still come from the alternate ($device_uuid was overridden),
		// template, label, profile and user stay the phone's own (provision.php:788).
		"disabled alternate": {func(_, l *model.Device) { l.Enabled = false }, "ext-1002", "yealink/t54w", "Desk", "own", "alternate_applied", true},
		// Different vendor: template stays the phone's own (provision.php:791).
		"different vendor": {func(_, l *model.Device) { l.Vendor = "snom"; l.Template = "snom/3xx" }, "ext-1002", "yealink/t54w", "Guest", "theirs", "alternate_applied", true},
		// Vendor compare is case-insensitive on the phone side like provision.php:574 strtolower().
		"mixed case phone vendor": {func(p, _ *model.Device) { p.Vendor = "Yealink" }, "ext-1002", "yealink/t46s", "Guest", "theirs", "alternate_applied", true},
		// Disabled phone: provision.php:773 filters device_enabled = true before reading device_uuid_alternate.
		"disabled phone":         {func(p, _ *model.Device) { p.Enabled = false }, "ext-1001", "yealink/t54w", "Desk", "own", "", false},
		"disabled phone no alt1": {func(p, l *model.Device) { p.Enabled = false; l.Lines = nil; l.UserUUID = ""; l.Username = "" }, "ext-1001", "yealink/t54w", "Desk", "own", "", false},
		"disabled phone missing": {func(p, _ *model.Device) { p.Enabled = false; p.AlternateUUID = "gone" }, "ext-1001", "yealink/t54w", "Desk", "own", "", false},
		"missing":                {func(p, _ *model.Device) { p.AlternateUUID = "gone" }, "ext-1001", "yealink/t54w", "Desk", "own", "alternate_missing", true},
		"none":                   {func(p, _ *model.Device) { p.AlternateUUID = "" }, "ext-1001", "yealink/t54w", "Desk", "own", "", true},
	} {
		t.Run(name, func(t *testing.T) {
			p, l := phone, lent
			if tc.change != nil {
				tc.change(&p, &l)
			}
			doc, err := Translate(&model.Config{
				Domains: []model.Domain{{UUID: "dom-1", Name: "one.example"}},
				Extensions: []model.Extension{{UUID: "ext-1001", DomainUUID: "dom-1", Extension: "1001"},
					{UUID: "ext-1002", DomainUUID: "dom-1", Extension: "1002"}},
				DeviceProfiles: []model.DeviceProfile{profile("own", "own", true), profile("theirs", "theirs", false)},
				Devices:        []model.Device{p, l},
			}, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if len(doc.Devices) != 1 { // the device with the MAC of zeros is no phone
				t.Fatalf("devices: %+v", doc.Devices)
			}
			got := doc.Devices[0]
			if got.DeviceUUID != "phone" || got.MAC != "001565aabb01" || got.TemplateID != tc.template || got.Enabled != tc.enabled {
				t.Errorf("not the phone itself: %+v", got)
			}
			if got.ExtensionUUID != tc.extension || "ext-"+got.Keys["line"][0].Value != tc.extension ||
				got.Settings["device_label"] != tc.label || got.Settings["location"] != tc.location {
				t.Errorf("got %+v", got)
			}
			for _, kind := range []string{"alternate_applied", "alternate_missing"} {
				found := false
				for _, f := range doc.Findings {
					found = found || f.Kind == kind && f.Level == LevelWarning
				}
				if found != (kind == tc.finding) {
					t.Errorf("finding %s: %v", kind, found)
				}
			}
		})
	}
}

func TestTranslateRefusesUnknownModelOverride(t *testing.T) {
	d := baseDevice("001565aabb01", "yealink/t54w")
	for name, source := range map[string]string{
		"unknown":    "acme/nope",
		"wrong case": "Yealink/T54W",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Translate(singleIR(d), Options{Substitutions: map[string]string{source: "yealink/t43u"}})
			if err == nil || !strings.Contains(err.Error(), source) {
				t.Fatalf("Translate with unknown model override %q: err = %v", source, err)
			}
		})
	}
}

func TestTranslateRefusesABadLineTransportOrPort(t *testing.T) {
	for _, o := range []Options{{Transport: "tpc"}, {Port: "sip"}, {Port: "0"}, {Port: "70600"}} {
		if _, err := Translate(&model.Config{}, o); err == nil || !strings.Contains(err.Error(), "--line-") {
			t.Errorf("%+v: err = %v", o, err)
		}
	}
	if _, err := Translate(&model.Config{}, Options{Transport: " TLS", Port: "7061 "}); err != nil {
		t.Error(err)
	}
}
