package report

import (
	"slices"
	"strings"
	"testing"
	"time"

	"fusionpbx-migration/internal/mapping"
	"fusionpbx-migration/internal/model"
)

var now = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

func testConfig() *model.Config {
	cfg := &model.Config{
		Meta: model.Meta{FusionVersion: "5.6.4-dev", BaselineOK: true, Source: "test.db"},
		Domains: []model.Domain{
			{UUID: "d1", Name: "pbx.example.com"},
		},
		Extensions: []model.Extension{
			{UUID: "e1", Extension: "1000", Password: "Strong-Pass-1", Enabled: true},
			{UUID: "e2", Extension: "1001", Enabled: true}, // no password
			{UUID: "e3", Extension: "1002", Password: "pw", Enabled: false},
			{UUID: "e4", Extension: "1003", Password: "1234", Enabled: true}, // weak
		},
		Dialplans: []model.Dialplan{
			{UUID: "p1", Context: "public", Enabled: true},
			{UUID: "p2", Context: "default", Enabled: true},
		},
		TimeConds: []model.TimeCondition{{UUID: "t1", Enabled: true}},
		IVRMenus:  []model.IVRMenu{{UUID: "i1"}},
		Queues: []model.Queue{
			{UUID: "q1", Name: "support", Extension: "7300", Strategy: "longest-idle-agent"},
		},
		Voicemails: []model.Voicemail{{UUID: "v1", Enabled: true}},
		Gateways:   []model.Gateway{{UUID: "g1", Enabled: true}},
		Recordings: []model.Recording{{UUID: "r1"}},
		ACLs: []model.AccessControl{
			{UUID: "a1", Name: "providers", Default: "deny", Nodes: []string{"allow 203.0.113.0/24", "deny 198.51.100.0/24"}},
		},
		Destinations: []model.Destination{
			{UUID: "ds1", Number: "8025550102", Type: "inbound", Enabled: true},
			{UUID: "ds2", Number: `^\+?1?(21655501\d\d)$`, Type: "inbound", Enabled: true},
		},
		Warnings: []model.Warning{{Feature: "dialplans", ObjectID: "p1", Detail: "not valid RE2"}},
		Unmapped: []model.UnmappedRow{
			{Table: "v_extensions", UUID: "e9", Fields: map[string]string{"extension": "broken"}, Reason: "missing extension_uuid"},
			{Table: "v_users", Reason: "table not modeled (12 rows)"},
			{Table: "v_fifo", Reason: "table not modeled (1 rows)"},
			{Table: "v_mystery", Reason: "table not modeled (3 rows)"},
		},
	}
	return cfg
}

func find(t *testing.T, r *Report, feature string, st Status) []Entry {
	t.Helper()
	var out []Entry
	for _, e := range r.Entries {
		if e.Feature == feature && e.Status == st {
			out = append(out, e)
		}
	}
	return out
}

func TestBuildPlanned(t *testing.T) {
	r := Build(testConfig(), nil, now)

	if r.Summary[StatusMigrated] == 0 || r.Summary[StatusManualFollowUp] == 0 {
		t.Fatalf("summary missing counts: %v", r.Summary)
	}
	// Planned: no --execute, so provisioning entries carry the plan note.
	dom := find(t, r, "domains", StatusMigrated)
	if len(dom) != 1 || !strings.Contains(dom[0].Detail, "planned") {
		t.Errorf("domains entry = %+v, want one planned entry", dom)
	}
	// Extensions: one credential, one disabled, one passwordless follow-up.
	ext := find(t, r, "extensions", StatusMigrated)
	if len(ext) != 1 || !strings.Contains(ext[0].Detail, "1 migrate as SIP credentials") {
		t.Errorf("extensions entry = %+v", ext)
	}
	fu := find(t, r, "extensions", StatusManualFollowUp)
	if len(fu) != 2 || fu[0].ObjectID != "1001" || fu[1].ObjectID != "1003" || !strings.Contains(fu[1].Detail, "credential rule") {
		t.Errorf("credential follow-ups = %+v", fu)
	}
	// Queues: approximated (agents rung directly), never "migrated".
	q := find(t, r, "queues", StatusApproximated)
	if len(q) != 1 || !strings.Contains(q[0].Detail, "longest-idle-agent") || q[0].ObjectID != "7300-support" {
		t.Errorf("queue entry = %+v", q)
	}
	// ACL: not mapped unless the operator opted in.
	if len(find(t, r, "access_controls", StatusMigrated)) != 0 {
		t.Error("an unmapped ACL must not report migrated")
	}
	acl := find(t, r, "access_controls", StatusManualFollowUp)
	if len(acl) != 1 || !strings.Contains(acl[0].Detail, "--map-acl providers=") {
		t.Errorf("ACL entry = %+v", acl)
	}
	// Destinations: DIDs listed, patterns flagged.
	ds := find(t, r, "destinations", StatusManualFollowUp)
	if len(ds) != 2 || !strings.Contains(ds[0].Detail, "+18025550102") {
		t.Errorf("destinations = %+v", ds)
	}
	// Model warnings surface.
	if w := find(t, r, "dialplans", StatusManualFollowUp); len(w) != 1 || w[0].ObjectID != "p1" {
		t.Errorf("warnings = %+v", w)
	}
	// GAP features.
	if len(find(t, r, "voicemail", StatusMigrated)) != 1 {
		t.Error("voicemail must be migrated (TwiML <Record> + copied messages/greetings)")
	}
	if len(find(t, r, "gateways", StatusManualFollowUp)) != 1 {
		t.Error("gateways must be manual follow-up")
	}
	// Unmapped: row-level follow-up, known gap table, unknown table.
	rowFU := find(t, r, "v_extensions", StatusManualFollowUp)
	if len(rowFU) != 1 || rowFU[0].ObjectID != "e9" {
		t.Errorf("unmapped row entry = %+v", rowFU)
	}
	if fifo := find(t, r, "v_fifo", StatusNotMigratable); len(fifo) != 1 || !strings.Contains(fifo[0].Detail, "not carried out") {
		t.Errorf("v_fifo entry = %+v", fifo)
	}
	users := find(t, r, "v_users", StatusNotMigratable)
	if len(users) != 1 || !strings.Contains(users[0].Detail, "per-extension user model") {
		t.Errorf("v_users entry = %+v", users)
	}
	if len(find(t, r, "v_mystery", StatusNotMigratable)) != 1 {
		t.Error("unknown table must be not-migratable")
	}
	// Every summary count matches the entries.
	total := 0
	for _, n := range r.Summary {
		total += n
	}
	if total != len(r.Entries) {
		t.Errorf("summary total %d != %d entries", total, len(r.Entries))
	}
}

func TestBuildExecuted(t *testing.T) {
	cfg := testConfig()
	cfg.Provisioned = model.Provisioned{
		AccountSid:   "AC00000000000000000000000000000001",
		SIPDomains:   map[string]string{"pbx.example.com": "pbx-example-com.vml.voice.tel"},
		ACLs:         map[string]string{"a1": "IA00000000000000000000000000000001"},
		PhoneNumbers: map[string]string{"+16315550104": "PN00000000000000000000000000000001"},
	}
	r := Build(cfg, nil, now)

	dom := find(t, r, "domains", StatusMigrated)
	if len(dom) != 1 || strings.Contains(dom[0].Detail, "planned") ||
		!strings.Contains(dom[0].Detail, "pbx-example-com.vml.voice.tel") {
		t.Errorf("domains entry = %+v", dom)
	}
	if acl := find(t, r, "access_controls", StatusMigrated); len(acl) != 1 || !strings.Contains(acl[0].Detail, "IA00000000000000000000000000000001") {
		t.Errorf("mapped ACL entry = %+v", acl)
	}
	pn := find(t, r, "phone_numbers", StatusMigrated)
	if len(pn) != 1 || pn[0].ObjectID != "+16315550104" {
		t.Errorf("phone entry = %+v", pn)
	}
}

func TestBuildStrippedRuntimeDocument(t *testing.T) {
	cfg := model.StripSecrets(testConfig())
	r := Build(cfg, nil, now)
	for _, e := range find(t, r, "extensions", StatusManualFollowUp) {
		t.Errorf("a stripped document cannot judge passwords: %+v", e)
	}
}

func TestTextRendering(t *testing.T) {
	r := Build(testConfig(), nil, now)
	txt := r.Text()
	for _, want := range []string{
		"FusionPBX 5.6.4-dev",
		"migrated=", "manual-follow-up=",
		"MIGRATED:", "NOT-MIGRATABLE:", "MANUAL-FOLLOW-UP:",
		"voicemail",
	} {
		if !strings.Contains(txt, want) {
			t.Errorf("text missing %q", want)
		}
	}
}

func TestTextOutOfBaseline(t *testing.T) {
	cfg := testConfig()
	cfg.Meta.BaselineOK = false
	txt := Build(cfg, nil, now).Text()
	if !strings.Contains(txt, "WARNING") {
		t.Error("out-of-range version must warn")
	}
}

func TestUnusableIdentitiesAreFollowUps(t *testing.T) {
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}, {UUID: "d2", Name: "---"}},
		Extensions: []model.Extension{
			{UUID: "e1", DomainUUID: "d1", Extension: "1001-desk", Password: "Secret-Pass-1", Enabled: true},
			{UUID: "e2", DomainUUID: "d2", Extension: "2000", Password: "Secret-Pass-1", Enabled: true},
		},
	}
	find := func(feature, id string) string {
		for _, e := range Build(cfg, nil, time.Now()).Entries {
			if e.Feature == feature && e.ObjectID == id && e.Status == StatusManualFollowUp {
				return e.Detail
			}
		}
		return ""
	}
	if d := find("domains", "---"); !strings.Contains(d, "--domain-label") {
		t.Errorf("domain follow-up = %q", d)
	}
	if d := find("extensions", "1001-desk"); !strings.Contains(d, "letters and digits") {
		t.Errorf("extension follow-up = %q", d)
	}
	// A label the operator supplied to map settles the domain.
	cfg.Provisioned.SIPDomains = map[string]string{"---": "site2.vml.voice.tel"}
	if d := find("domains", "---"); d != "" {
		t.Errorf("labelled domain still reported: %q", d)
	}
}

func TestGeneratedPasswordNotReportedWithoutSIPDomain(t *testing.T) {
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}, {UUID: "d2", Name: "---"}},
		Extensions: []model.Extension{
			{UUID: "e1", DomainUUID: "d1", Extension: "1000", Password: "Secret-Pass-1", Enabled: true},
			{UUID: "e2", DomainUUID: "d2", Extension: "2000", Password: "Secret-Pass-1", Enabled: true},
		},
	}
	ledger := &mapping.State{}
	ledger.GeneratePasswords(cfg, mapping.PasswordsAll)
	r := Build(cfg, ledger, now)
	var got []Entry
	for _, e := range find(t, r, "extensions", StatusManualFollowUp) {
		if strings.Contains(e.Detail, "generated SIP password") {
			got = append(got, e)
		}
	}
	if len(got) != 1 || got[0].ObjectID != "1000" {
		t.Errorf("generated passwords without a domain label = %+v", got)
	}
	cfg.Provisioned.SIPDomains = map[string]string{"---": "site2.vml.voice.tel"}
	r = Build(cfg, ledger, now)
	got = nil
	for _, e := range find(t, r, "extensions", StatusManualFollowUp) {
		if strings.Contains(e.Detail, "generated SIP password") {
			got = append(got, e)
		}
	}
	if len(got) != 2 || got[0].ObjectID != "1000" || got[1].ObjectID != "2000" {
		t.Errorf("generated passwords on labelled domains = %+v", got)
	}
}

func TestPendingMediaIsFollowUpNotMigrated(t *testing.T) {
	cfg := testConfig()
	cfg.Voicemails = []model.Voicemail{{
		Enabled:  true,
		UUID:     "v1",
		NameFile: "media/name.wav", // no NameURL yet
		Messages: []model.VoicemailMessage{
			{UUID: "m1", MediaFile: "media/m1.wav"},
			{UUID: "m2", MediaFile: "media/m2.wav", MigratedURL: "https://media.example/m2.wav"},
		},
	}}
	cfg.VoicemailGreetings = []model.VoicemailGreeting{{UUID: "g1", MediaFile: "media/g.wav"}}
	cfg.Recordings = []model.Recording{
		{UUID: "r1", MediaFile: "media/r1.wav"},
		{UUID: "r2", MediaFile: "media/r2.wav", MigratedURL: "https://media.example/r2.wav"},
	}
	r := Build(cfg, nil, now)

	// Voicemail audio: greeting g1, mailbox name, m1, m2 = 4 total; 3 pending.
	vm := find(t, r, "voicemail", StatusMigrated)
	if len(vm) != 1 {
		t.Fatalf("voicemail migrated entries = %+v", vm)
	}
	if !strings.Contains(vm[0].Detail, "3 of 4 audio file(s) still need upload") {
		t.Errorf("voicemail migrated detail must not claim upload: %q", vm[0].Detail)
	}
	if strings.Contains(vm[0].Detail, "all 4") {
		t.Errorf("voicemail detail claims all uploaded: %q", vm[0].Detail)
	}
	vmFU := find(t, r, "voicemail", StatusManualFollowUp)
	if len(vmFU) != 1 || !strings.Contains(vmFU[0].Detail, "3 of 4 voicemail audio file(s)") {
		t.Errorf("voicemail pending media follow-up = %+v", vmFU)
	}

	// Recordings: r1 pending, r2 uploaded; pending drives the follow-up and
	// only the uploaded share is reported migrated.
	recFU := find(t, r, "recordings", StatusManualFollowUp)
	if len(recFU) != 1 || !strings.Contains(recFU[0].Detail, "1 of 2 recording(s) in the library are not uploaded") {
		t.Errorf("recordings pending follow-up = %+v", recFU)
	}
	recMig := find(t, r, "recordings", StatusMigrated)
	if len(recMig) != 1 || !strings.Contains(recMig[0].Detail, "1 of 2 recording(s) in the library uploaded") {
		t.Errorf("recordings uploaded entry = %+v", recMig)
	}
}

func TestUploadedMediaIsMigrated(t *testing.T) {
	cfg := testConfig()
	cfg.Voicemails = []model.Voicemail{{
		Enabled:  true,
		UUID:     "v1",
		NameFile: "media/name.wav",
		NameURL:  "https://media.example/name.wav",
		Messages: []model.VoicemailMessage{
			{UUID: "m1", MediaFile: "media/m1.wav", MigratedURL: "https://media.example/m1.wav"},
		},
	}}
	cfg.VoicemailGreetings = []model.VoicemailGreeting{
		{UUID: "g1", MediaFile: "media/g.wav", MigratedURL: "https://media.example/g.wav"},
	}
	cfg.Recordings = []model.Recording{
		{UUID: "r1", MediaFile: "media/r1.wav", MigratedURL: "https://media.example/r1.wav"},
	}
	r := Build(cfg, nil, now)

	vm := find(t, r, "voicemail", StatusMigrated)
	if len(vm) != 1 || !strings.Contains(vm[0].Detail, "all 3 audio file(s) uploaded") {
		t.Errorf("voicemail migrated detail = %+v", vm)
	}
	if fu := find(t, r, "voicemail", StatusManualFollowUp); len(fu) != 0 {
		t.Errorf("uploaded voicemail must have no pending follow-up: %+v", fu)
	}
	rec := find(t, r, "recordings", StatusMigrated)
	if len(rec) != 1 || !strings.Contains(rec[0].Detail, "1 of 1 recording(s) in the library uploaded") {
		t.Errorf("recordings migrated detail = %+v", rec)
	}
	if fu := find(t, r, "recordings", StatusManualFollowUp); len(fu) != 0 {
		t.Errorf("uploaded recordings must have no pending follow-up: %+v", fu)
	}
}

func TestGeneratedPasswordsAreReportedWithoutTheirValue(t *testing.T) {
	cfg := testConfig()
	ledger := &mapping.State{}
	ledger.GeneratePasswords(cfg, mapping.PasswordsWeak)
	fresh := testConfig()
	r := Build(fresh, ledger, time.Now())
	var got []string
	for _, e := range r.Entries {
		if e.Feature == "extensions" && strings.Contains(e.Detail, "generated SIP password") {
			got = append(got, e.ObjectID)
		}
		if strings.Contains(e.Detail, "no credential:") {
			t.Errorf("%s still reported without a credential", e.ObjectID)
		}
	}
	if strings.Join(got, ",") != "1001,1003" {
		t.Errorf("reported = %v", got)
	}
	for _, g := range ledger.Passwords {
		if strings.Contains(r.Text(), g.Password) {
			t.Error("the report contains a password")
		}
	}
	for _, e := range fresh.Extensions {
		if e.UUID == "e4" && e.Password != "1234" {
			t.Error("Build changed the caller's configuration")
		}
	}
}

func TestProvisionCodesAreSummarized(t *testing.T) {
	now := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	ledger := &mapping.State{Created: map[string]mapping.Created{"credential:e1": {Sid: "CR1"}}, Codes: map[string]mapping.ProvisionCode{
		"e1": {Code: "AAAA-BBBB", ExpiresAt: now.AddDate(0, 0, 9), CredentialSid: "CR1"},
		"e2": {Code: "CCCC-DDDD", ExpiresAt: now.AddDate(0, 0, -1)},
		"e4": {Code: "EEEE-FFFF", ExpiresAt: now.AddDate(0, 0, 9), CredentialSid: "CRold"}, // neither
	}}
	txt := Build(testConfig(), ledger, now).Text()
	for _, want := range []string{"1 app provision code(s) to hand out", "2027-01-04", "1 app provision code(s) have expired", "1 app provision code(s) no longer work"} {
		if !strings.Contains(txt, want) {
			t.Errorf("report lacks %q", want)
		}
	}
	if strings.Contains(txt, "AAAA") {
		t.Error("the report contains a code")
	}
	// An unexpired unusable code alone is reported, and not as expired.
	only := &mapping.State{Created: map[string]mapping.Created{"credential:e1": {Sid: "CR1"}}, Codes: map[string]mapping.ProvisionCode{
		"e1": {Code: "AAAA-BBBB", ExpiresAt: now.AddDate(0, 0, 9), CredentialSid: "CRold"},
	}}
	txt = Build(testConfig(), only, now).Text()
	if !strings.Contains(txt, "1 app provision code(s) no longer work") {
		t.Errorf("report lacks unusable-code notice:\n%s", txt)
	}
	if strings.Contains(txt, "have expired") || strings.Contains(txt, "to hand out") {
		t.Errorf("unusable code reported as valid or expired:\n%s", txt)
	}
	// Running codes again does nothing for an extension that is disabled or gone.
	cfg := testConfig()
	for i := range cfg.Extensions {
		cfg.Extensions[i].Enabled = cfg.Extensions[i].UUID != "e1"
	}
	off := &mapping.State{Created: map[string]mapping.Created{"credential:e1": {Sid: "CR1"}, "credential:gone": {Sid: "CR2"}}, Codes: map[string]mapping.ProvisionCode{
		"e1":     {ExpiresAt: now.AddDate(0, 0, 9), CredentialSid: "CR1"},
		"gone":   {ExpiresAt: now.AddDate(0, 0, 9), CredentialSid: "CR2"},
		"gone-2": {ExpiresAt: now.AddDate(0, 0, -1)},
		"gone-3": {ExpiresAt: now.AddDate(0, 0, 9), CredentialSid: "CR3"}, // its login is deleted
	}}
	txt = Build(cfg, off, now).Text()
	if !strings.Contains(txt, "2 app provision code(s) of extensions that are disabled or gone") {
		t.Errorf("report lacks the codes of disabled extensions:\n%s", txt)
	}
	if strings.Contains(txt, "fusion-migrate codes") {
		t.Errorf("report advises codes for a disabled extension:\n%s", txt)
	}
}

func TestDevicesAreReported(t *testing.T) {
	cfg := &model.Config{
		Domains:    []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Extensions: []model.Extension{{UUID: "e1", DomainUUID: "d1", Extension: "1000", Password: "Secret-Pass-1", Enabled: true}},
		Devices: []model.Device{
			{UUID: "p1", MAC: "001565aabb01", Template: "yealink/t54w", DomainUUID: "d1", Enabled: true, Lines: []model.DeviceLine{{LineNumber: "1", UserID: "1000", Enabled: true}}},
			{UUID: "p2", MAC: "001565aabb02", Template: "acme/phone", DomainUUID: "d1", Enabled: true, Lines: []model.DeviceLine{{LineNumber: "1", UserID: "1000", Enabled: true}}},
		},
	}
	txt := Build(cfg, &mapping.State{Devices: map[string]mapping.ImportedDevice{"001565aabb01": {}}}, time.Now()).Text()
	for _, want := range []string{"1 of 2 desk phone(s) can be imported", "1 imported so far", "[001565aabb02]"} {
		if !strings.Contains(txt, want) {
			t.Errorf("report lacks %q:\n%s", want, txt)
		}
	}
	if txt := Build(model.StripSecrets(cfg), nil, time.Now()).Text(); !strings.Contains(txt, "Run the report on the IR") {
		t.Errorf("runtime document: %s", txt)
	}
}

func TestVoicemailAudioCountsMessageAndIntroSeparately(t *testing.T) {
	cfg := testConfig()
	cfg.Voicemails = []model.Voicemail{{
		Enabled: true,
		UUID:    "v1",
		Messages: []model.VoicemailMessage{
			{UUID: "both-pending", MediaFile: "m/1.wav", IntroFile: "m/1-intro.wav"},
			{UUID: "media-up-intro-pending", MediaFile: "m/2.wav", MigratedURL: "https://media.example/2.wav", IntroFile: "m/2-intro.wav"},
			{UUID: "intro-only", IntroFile: "m/3-intro.wav"},
			{UUID: "both-uploaded", MediaFile: "m/4.wav", MigratedURL: "https://media.example/4.wav", IntroFile: "m/4-intro.wav", IntroURL: "https://media.example/4-intro.wav"},
		},
	}}
	r := Build(cfg, nil, now)
	// Audio files: 4 messages, one of them not in the database, and 4
	// introductions; pending: msg1, intro1, intro2, msg3, intro3.
	vm := find(t, r, "voicemail", StatusMigrated)
	if len(vm) != 1 || !strings.Contains(vm[0].Detail, "5 of 8 audio file(s) still need upload") {
		t.Errorf("voicemail migrated detail = %+v", vm)
	}
	fu := find(t, r, "voicemail", StatusManualFollowUp)
	if len(fu) != 1 || !strings.Contains(fu[0].Detail, "5 of 8 voicemail audio file(s)") {
		t.Errorf("voicemail pending follow-up = %+v", fu)
	}

	// Only the uploaded message + both files uploaded: 7 total, 0 pending.
	cfg.Voicemails = []model.Voicemail{{
		Enabled: true,
		UUID:    "v1",
		Messages: []model.VoicemailMessage{
			{UUID: "one", MediaFile: "m/1.wav", MigratedURL: "https://media.example/1.wav"},
			{UUID: "two", MediaFile: "m/2.wav", MigratedURL: "https://media.example/2.wav", IntroFile: "m/2-intro.wav", IntroURL: "https://media.example/2-intro.wav"},
		},
	}}
	r = Build(cfg, nil, now)
	vm = find(t, r, "voicemail", StatusMigrated)
	if len(vm) != 1 || !strings.Contains(vm[0].Detail, "all 3 audio file(s) uploaded") {
		t.Errorf("uploaded voicemail detail = %+v", vm)
	}
	if fu := find(t, r, "voicemail", StatusManualFollowUp); len(fu) != 0 {
		t.Errorf("no follow-up expected: %+v", fu)
	}
}

func TestDisabledExtensionsHaveNoFollowUpsOrRecordings(t *testing.T) {
	cfg := testConfig()
	cfg.Extensions[0].Enabled = false
	cfg.Extensions[0].Vars = map[string]string{"user_record": "all"}
	cfg.Extensions[0].Language = "fr"
	cfg.Extensions[0].AuthACL = "providers"
	cfg.Extensions[0].ParamNames = []string{"auth_acl"}
	r := Build(cfg, nil, now)
	for _, e := range r.Entries {
		if e.ObjectID == "1000" || e.Feature == "call_recording" {
			t.Errorf("disabled extension reported: %+v", e)
		}
	}
}

func TestCallRecordingIsReported(t *testing.T) {
	cfg := testConfig()
	if got := find(t, Build(cfg, nil, now), "call_recording", StatusApproximated); len(got) != 0 {
		t.Errorf("nothing is recorded: %+v", got)
	}
	cfg.Extensions = []model.Extension{{Enabled: true, Vars: map[string]string{"user_record": "all"}}, {Enabled: true, Vars: map[string]string{"user_record": "inbound"}}, {}}
	cfg.Queues = []model.Queue{{RecordTemplate: "/r/${uuid}.wav", Agents: []model.QueueAgent{{Record: true}, {}}}}
	got := find(t, Build(cfg, nil, now), "call_recording", StatusApproximated)
	if len(got) != 1 || !strings.Contains(got[0].Detail, "2 extension(s), 1 queue(s) and 1 queue agent(s)") || !strings.Contains(got[0].Detail, "; 1 extension(s) ask for one direction only") {
		t.Errorf("call recording: %+v", got)
	}
}

func TestReportMappedGateways(t *testing.T) {
	cfg := &model.Config{
		Domains:     []model.Domain{{UUID: "d1", Name: "a.example.com"}},
		Gateways:    []model.Gateway{{UUID: "g1", Name: "acme", Enabled: true}, {UUID: "g2", Name: "other", Enabled: true}},
		Provisioned: model.Provisioned{ByocTrunks: map[string]string{"g1": "BY1"}},
	}
	r := Build(cfg, nil, time.Now())
	if rows := find(t, r, "gateways", StatusApproximated); len(rows) != 1 || !strings.Contains(rows[0].Detail, "BY1") {
		t.Errorf("mapped gateway: %+v", rows)
	}
	rows := find(t, r, "gateways", StatusManualFollowUp)
	if len(rows) != 2 || !strings.HasPrefix(rows[1].Detail, "1 SIP gateway(s)") {
		t.Errorf("follow-ups: %+v", rows)
	}
}

func TestDisabledRulesAreNotCounted(t *testing.T) {
	cfg := &model.Config{
		CallFlows:   []model.CallFlow{{UUID: "cf1", Enabled: false}, {UUID: "cf2", Enabled: true}},
		FollowMes:   []model.FollowMe{{UUID: "f1", Enabled: false}, {UUID: "f2", Enabled: true}},
		CallBlocks:  []model.CallBlock{{UUID: "c1", Enabled: false}, {UUID: "c2", Enabled: true}},
		PINNumbers:  []model.PINNumber{{UUID: "p1", Enabled: false}, {UUID: "p2", Enabled: true}},
		Conferences: []model.Conference{{UUID: "k1", Enabled: false}, {UUID: "k2", Enabled: true}},
	}
	r := Build(cfg, nil, now)
	for feature, want := range map[string]string{
		"call_flows":  "1 call flow(s)",
		"follow_me":   "1 follow-me rule(s)",
		"call_block":  "1 call block rule(s)",
		"pin_numbers": "1 PIN number(s)",
		"conferences": "1 conference center(s)",
	} {
		got := find(t, r, feature, StatusApproximated)
		if len(got) != 1 || !strings.Contains(got[0].Detail, want) {
			t.Errorf("%s = %+v, want %q", feature, got, want)
		}
	}
	cfg.CallFlows, cfg.FollowMes, cfg.CallBlocks = cfg.CallFlows[:1], cfg.FollowMes[:1], cfg.CallBlocks[:1]
	cfg.PINNumbers, cfg.Conferences = cfg.PINNumbers[:1], cfg.Conferences[:1]
	r = Build(cfg, nil, now)
	for _, feature := range []string{"call_flows", "follow_me", "call_block", "pin_numbers", "conferences"} {
		if got := find(t, r, feature, StatusApproximated); len(got) != 0 {
			t.Errorf("disabled-only %s reported: %+v", feature, got)
		}
	}
}

func TestMultiExtensionDialplanIsCountedOnce(t *testing.T) {
	cfg := &model.Config{Dialplans: []model.Dialplan{
		{UUID: "multi", Context: "public", Enabled: true},
		{UUID: "multi", Context: "public", Enabled: true}, // second <extension> of the same dialplan
		{UUID: "other", Context: "public", Enabled: true},
	}}
	dp := find(t, Build(cfg, nil, now), "dialplans", StatusApproximated)
	if len(dp) != 1 || !strings.Contains(dp[0].Detail, "2 dialplan(s)") || !strings.Contains(dp[0].Detail, "public=2") {
		t.Errorf("dialplans = %+v, want two dialplans and public=2", dp)
	}
}

func TestDisabledDialplansAndTimeConditionsAreNotCounted(t *testing.T) {
	cfg := &model.Config{
		Dialplans: []model.Dialplan{
			{UUID: "on", Context: "public", Enabled: true},
			{UUID: "off", Context: "disabled", Enabled: false, Details: []model.DialplanDetail{{
				Tag: "action", Type: "valet_park", Data: "lot", Enabled: true}}},
		},
		TimeConds: []model.TimeCondition{{UUID: "t-on", Enabled: true}, {UUID: "t-off", Enabled: false}},
	}
	r := Build(cfg, nil, now)
	dp := find(t, r, "dialplans", StatusApproximated)
	if len(dp) != 1 || !strings.Contains(dp[0].Detail, "1 dialplan(s)") ||
		!strings.Contains(dp[0].Detail, "public=1") || strings.Contains(dp[0].Detail, "disabled=") {
		t.Errorf("dialplans = %+v", dp)
	}
	tc := find(t, r, "time_conditions", StatusApproximated)
	if len(tc) != 1 || !strings.Contains(tc[0].Detail, "1 time condition(s)") {
		t.Errorf("time conditions = %+v", tc)
	}
	if got := find(t, r, "dialplans", StatusNotMigratable); len(got) != 0 {
		t.Errorf("disabled dialplan actions reported: %+v", got)
	}
	cfg.Dialplans, cfg.TimeConds = cfg.Dialplans[1:], cfg.TimeConds[1:]
	r = Build(cfg, nil, now)
	if len(find(t, r, "dialplans", StatusApproximated)) != 0 || len(find(t, r, "time_conditions", StatusApproximated)) != 0 {
		t.Errorf("disabled-only entries reported: %+v", r.Entries)
	}
}

func TestDisabledGatewayIsNotReported(t *testing.T) {
	cfg := &model.Config{
		Gateways:    []model.Gateway{{UUID: "g1", Name: "off", Enabled: false}, {UUID: "g2", Name: "old", Enabled: false}},
		Provisioned: model.Provisioned{ByocTrunks: map[string]string{"g2": "BY2"}},
	}
	r := Build(cfg, nil, now)
	if got := find(t, r, "gateways", StatusApproximated); len(got) != 0 {
		t.Errorf("disabled mapped gateway reported: %+v", got)
	}
	if got := find(t, r, "gateways", StatusManualFollowUp); len(got) != 0 {
		t.Errorf("disabled gateway reported: %+v", got)
	}
}

func TestReportNumberTranslations(t *testing.T) {
	cfg := &model.Config{NumberTranslations: []model.NumberTranslation{{Name: "a", Enabled: true}, {Name: "b"}}}
	rows := find(t, Build(cfg, nil, time.Now()), "number_translations", StatusMigrated)
	if len(rows) != 1 || !strings.HasPrefix(rows[0].Detail, "1 number translation(s)") {
		t.Errorf("rows = %+v", rows)
	}
}

func TestSkippedDialplanActions(t *testing.T) {
	cfg := &model.Config{Dialplans: []model.Dialplan{{
		UUID: "dp", Name: "park", Enabled: true,
		Details: []model.DialplanDetail{
			{Tag: "action", Type: "valet_park", Data: "lot in", Enabled: true},
			{Tag: "action", Type: "answer", Enabled: true},
		},
	}}}
	var found int
	for _, row := range Build(cfg, nil, time.Now()).Entries {
		if strings.Contains(row.Detail, "not carried out by fusion-runtime") {
			found++
			if row.Status != StatusNotMigratable || !strings.Contains(row.Detail, "call parking (used in dialplan \"park\")") {
				t.Errorf("row %+v", row)
			}
		}
	}
	if found != 1 {
		t.Errorf("%d rows, want 1", found)
	}
}

func TestRingGroupSettingsLeftOut(t *testing.T) {
	cfg := testConfig()
	cfg.RingGroups = []model.RingGroup{
		{UUID: "g1", Name: "sales", Extension: "2000", NotCarriedOut: []string{"exit key 0", "call screening"}},
		{UUID: "g2", Name: "support", Extension: "2001"},
	}
	got := find(t, Build(cfg, nil, now), "ring_groups", StatusNotMigratable)
	if len(got) != 1 || got[0].ObjectID != "2000-sales" || !strings.Contains(got[0].Detail, "exit key 0, call screening") {
		t.Errorf("entries = %+v", got)
	}
}

func TestOfflineMembersAreReported(t *testing.T) {
	offline := map[string]string{"forward_user_not_registered_enabled": "true", "forward_user_not_registered_destination": "12165550101"}
	members := []model.RingGroupDestination{{Number: "1000"}, {Number: "1001"}}
	cfg := &model.Config{
		Extensions: []model.Extension{
			{UUID: "a", DomainUUID: "d1", Extension: "1000", Enabled: true, Vars: offline},
			{UUID: "b", DomainUUID: "d1", Extension: "1001", Enabled: true},
			{UUID: "c", DomainUUID: "d2", Extension: "1001", Enabled: true, Vars: offline}},
		RingGroups: []model.RingGroup{
			{UUID: "g1", DomainUUID: "d1", Name: "sales", Extension: "2000", Strategy: "simultaneous", Destinations: members},
			{UUID: "g2", DomainUUID: "d1", Name: "support", Extension: "2001", Strategy: "sequence", Destinations: members},
			{UUID: "g3", DomainUUID: "d1", Name: "one", Extension: "2002", Destinations: members[:1]}},
	}
	got := find(t, Build(cfg, nil, now), "ring_groups", StatusNotMigratable)
	if len(got) != 1 || got[0].ObjectID != "2000-sales" || !strings.Contains(got[0].Detail, "does not ring: 1000 → 12165550101;") {
		t.Errorf("entries = %+v", got)
	}
}

func TestOfflineMembersResolveAliasesAndForwards(t *testing.T) {
	offline := map[string]string{"forward_user_not_registered_enabled": "true", "forward_user_not_registered_destination": "12165550101"}
	cfg := &model.Config{
		Extensions: []model.Extension{
			{UUID: "a", DomainUUID: "d1", Extension: "1000", NumberAlias: "5000", Enabled: true, Vars: offline},
			{UUID: "b", DomainUUID: "d1", Extension: "1001", Enabled: true, ForwardEnabled: true, ForwardDest: "1002"},
			{UUID: "c", DomainUUID: "d1", Extension: "1002", Enabled: true, Vars: offline},
			{UUID: "d", DomainUUID: "d1", Extension: "1003", Enabled: true},
		},
		RingGroups: []model.RingGroup{
			{UUID: "g1", DomainUUID: "d1", Name: "sales", Extension: "2000", Strategy: "simultaneous", FollowForwards: true,
				Destinations: []model.RingGroupDestination{{Number: "5000"}, {Number: "1001"}}},
			{UUID: "g2", DomainUUID: "d1", Name: "alias", Extension: "2001", Strategy: "simultaneous",
				Destinations: []model.RingGroupDestination{{Number: "5000"}, {Number: "1003"}}},
			{UUID: "g3", DomainUUID: "d1", Name: "no-forward", Extension: "2002", Strategy: "simultaneous",
				Destinations: []model.RingGroupDestination{{Number: "1001"}, {Number: "1003"}}},
		},
	}
	got := find(t, Build(cfg, nil, now), "ring_groups", StatusNotMigratable)
	if len(got) != 2 {
		t.Fatalf("entries = %+v", got)
	}
	if got[0].ObjectID != "2000-sales" || !strings.Contains(got[0].Detail,
		"does not ring: 5000 → 12165550101, 1001 → 12165550101;") {
		t.Errorf("sales = %+v", got[0])
	}
	if got[1].ObjectID != "2001-alias" || !strings.Contains(got[1].Detail,
		"does not ring: 5000 → 12165550101;") {
		t.Errorf("alias = %+v", got[1])
	}
}

func TestPresenceDescriptionsMentionBLF(t *testing.T) {
	cfg := &model.Config{}
	for _, table := range []string{"v_presentity", "v_watchers"} {
		cfg.Unmapped = []model.UnmappedRow{{Table: table, Reason: "table not modeled (2 rows)"}}
		got := find(t, Build(cfg, nil, now), table, StatusNotMigratable)
		if len(got) != 1 {
			t.Fatalf("%s entry = %+v", table, got)
		}
		for _, want := range []string{"Event: dialog", "BLF", "not yet with a migrated phone", "operator panel", "feature lamps", "check"} {
			if !strings.Contains(got[0].Detail, want) {
				t.Errorf("%s detail lacks %q: %q", table, want, got[0].Detail)
			}
		}
	}
}

func TestPartialTablesAreApproximated(t *testing.T) {
	cfg := &model.Config{}
	for _, table := range []string{"v_notifications", "v_sip_profiles", "v_sip_profile_settings", "v_sip_profile_domains"} {
		cfg.Unmapped = []model.UnmappedRow{{Table: table, Reason: "table not modeled (1 rows)"}}
		if got := find(t, Build(cfg, nil, now), table, StatusApproximated); len(got) != 1 {
			t.Errorf("%s is not approximated: %+v", table, Build(cfg, nil, now).Entries)
		}
		if got := find(t, Build(cfg, nil, now), table, StatusNotMigratable); len(got) != 0 {
			t.Errorf("%s is still not-migratable: %+v", table, got)
		}
	}
}

func TestTablesWithoutEffectOnCalls(t *testing.T) {
	cfg := &model.Config{}
	for table, want := range map[string]string{
		"v_extension_users":       "portal users are assigned to an extension",
		"v_ring_group_users":      "calls are not affected",
		"v_conference_users":      "calls are not affected",
		"v_conference_room_users": "calls are not affected",
		"v_conference_profiles":   "its own settings",
		"v_conference_controls":   "keys that callers press",
		"v_menu_items":            "calls are not affected",
		"v_bridges":               "has a copy of it",
	} {
		cfg.Unmapped = []model.UnmappedRow{{Table: table, Reason: "table not modeled (2 rows)"}}
		if got := find(t, Build(cfg, nil, now), table, StatusNotMigratable); len(got) != 1 || !strings.Contains(got[0].Detail, want) {
			t.Errorf("%s: %+v", table, got)
		}
	}
}

func TestServerZoneConditionsReported(t *testing.T) {
	cfg := testConfig()
	cfg.Dialplans = append(cfg.Dialplans, model.Dialplan{UUID: "holiday", Name: "Christmas", Context: "public", Enabled: true,
		Details: []model.DialplanDetail{
			{Group: "0", Tag: "condition", Type: "destination_number", Data: "^500$", Enabled: true},
			{Group: "0", Tag: "condition", Type: "date-time", Data: "2026-12-25 05:00:00~2026-12-26 05:00:00", Enabled: true},
		}})
	got := find(t, Build(cfg, nil, now), "time_conditions", StatusManualFollowUp)
	if len(got) != 1 || !strings.Contains(got[0].Detail, "--default-tz") || !strings.Contains(got[0].Detail, "Christmas") {
		t.Fatalf("server-zone follow-up = %+v", got)
	}
	// A disabled dialplan (or a disabled condition) is not reported.
	cfg.Dialplans[len(cfg.Dialplans)-1].Enabled = false
	if got := find(t, Build(cfg, nil, now), "time_conditions", StatusManualFollowUp); len(got) != 0 {
		t.Fatalf("disabled dialplan reported: %+v", got)
	}
}

func TestTimedConferenceRoomsReported(t *testing.T) {
	cfg := testConfig()
	cfg.Conferences = []model.Conference{{UUID: "timed", Name: "board", Enabled: true,
		Rooms: []model.ConferenceRoom{{Enabled: true, StartDateTime: "2026-12-29 09:00:00"}}}}
	if got := find(t, Build(cfg, nil, now), "conferences", StatusManualFollowUp); len(got) != 1 || !strings.Contains(got[0].Detail, "--default-tz") || !strings.Contains(got[0].Detail, "board") {
		t.Errorf("timed room: %+v", got)
	}
	cfg.Conferences[0].Rooms[0].StartDateTime = ""
	if got := find(t, Build(cfg, nil, now), "conferences", StatusManualFollowUp); len(got) != 0 {
		t.Errorf("room without a time: %+v", got)
	}
}

func TestConferenceAccountCodeReported(t *testing.T) {
	const key = "conference_center/account_code_enabled/boolean"
	for _, tc := range []struct {
		global, domain string
		want           bool
	}{{"false", "", false}, {"true", "", true}, {"true", "false", false}, {"false", "true", true}} {
		cfg := testConfig()
		cfg.Domains[0].Settings = map[string]string{"global." + key: tc.global, key: tc.domain}
		cfg.Conferences = []model.Conference{
			{UUID: "c1", DomainUUID: cfg.Domains[0].UUID, Name: "board", Enabled: true},
			{UUID: "c2", DomainUUID: cfg.Domains[0].UUID, Name: "retired"},
		}
		got := find(t, Build(cfg, nil, now), "conferences", StatusManualFollowUp)
		if (len(got) == 1) != tc.want {
			t.Errorf("%+v: %+v", tc, got)
		} else if tc.want && (!strings.Contains(got[0].Detail, "board") || strings.Contains(got[0].Detail, "retired")) {
			t.Errorf("%+v: %s", tc, got[0].Detail)
		}
	}
}

func TestSiteCountry(t *testing.T) {
	for _, tc := range []struct {
		prefix, country string
		status          Status
		want            string
	}{
		{"44", "1", StatusManualFollowUp, "inbound numbers of country 44"},
		{"44", "", StatusManualFollowUp, "inbound numbers of country 44"},
		{"44", "44", StatusApproximated, "numbers of country 44"},
		{"1", "1", "", ""},
		{"", "", "", ""},
	} {
		cfg := &model.Config{Variables: map[string]string{"default_countrycode": tc.country},
			Destinations: []model.Destination{{Number: "2079460000", Prefix: tc.prefix, Enabled: true}}}
		var got []Entry
		for _, e := range Build(cfg, nil, now).Entries {
			if strings.Contains(e.Detail, "default_countrycode") {
				got = append(got, e)
			}
		}
		if tc.want == "" && len(got) == 0 {
			continue
		}
		if len(got) != 1 || got[0].Status != tc.status || !strings.Contains(got[0].Detail, tc.want) {
			t.Errorf("prefix %q, country %q: %+v", tc.prefix, tc.country, got)
		}
	}
}

func TestSiteCountryMismatchForOtherCountries(t *testing.T) {
	for _, tc := range []struct {
		name, country, number string
		warn                  string
	}{
		{"foreign inbound", "44", "+33123456789", "inbound numbers of country 33, but its switch variable default_countrycode is 44"},
		{"North American inbound", "44", "+12165550101", "inbound numbers of country 1, but its switch variable default_countrycode is 44"},
		{"matching inbound", "44", "+442079460000", ""},
		{"matching NANP inbound", "1", "+12165550101", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &model.Config{
				Variables:    map[string]string{"default_countrycode": tc.country},
				Destinations: []model.Destination{{Number: tc.number, Enabled: true}},
			}
			var approximated, followUp []Entry
			for _, e := range Build(cfg, nil, now).Entries {
				if !strings.Contains(e.Detail, "default_countrycode") {
					continue
				}
				switch e.Status {
				case StatusApproximated:
					approximated = append(approximated, e)
				case StatusManualFollowUp:
					followUp = append(followUp, e)
				}
			}
			if tc.country != "1" && (len(approximated) != 1 || !strings.Contains(approximated[0].Detail, "numbers of country "+tc.country)) {
				t.Errorf("approximated = %+v", approximated)
			}
			if tc.warn == "" {
				if len(followUp) != 0 {
					t.Errorf("unexpected follow-up = %+v", followUp)
				}
			} else if len(followUp) != 1 || !strings.Contains(followUp[0].Detail, tc.warn) {
				t.Errorf("follow-up = %+v, want %q", followUp, tc.warn)
			}
		})
	}
}

func TestSiteCountryWarnsAboutAreaCodeWithoutCountry(t *testing.T) {
	cfg := &model.Config{
		Variables: map[string]string{"default_countrycode": "44"},
		Destinations: []model.Destination{
			{Number: "79460000", AreaCode: "20", TrunkPrefix: "0", Type: "inbound", Enabled: true},
		},
	}
	got := find(t, Build(cfg, nil, now), "dialplans", StatusManualFollowUp)
	if len(got) != 1 || !strings.Contains(got[0].Detail, "inbound numbers with the area code 20 and no country code, but its switch variable default_countrycode is 44") {
		t.Errorf("entries = %+v", got)
	}
}

func TestForeignInboundNumbers(t *testing.T) {
	for _, tc := range []struct {
		d    model.Destination
		want string
	}{
		{model.Destination{Number: "+442079460000"}, "of country 44"},
		{model.Destination{Number: "+353201234567"}, "of country 353"},
		{model.Destination{Number: "+74951234567"}, "of country 7"},
		{model.Destination{Number: "2079460000", Prefix: "44", Type: "inbound"}, "of country 44"},
		{model.Destination{Number: `^\d{8}$`, Prefix: "+45"}, "of country 45"},
		{model.Destination{Number: "79460000", AreaCode: "20", TrunkPrefix: "0"}, "with the area code 20 and no country code"},
		{model.Destination{Number: "2079460000", Prefix: "44", Type: "outbound"}, ""},
		{model.Destination{Number: "+12165550101"}, ""},
		{model.Destination{Number: "+12425550101"}, ""},
		{model.Destination{Number: "5550101", AreaCode: "216"}, ""},
		{model.Destination{Number: "2165550101"}, ""},
		{model.Destination{Number: "7100"}, ""},
	} {
		tc.d.Enabled = true
		got := ""
		for _, e := range Build(&model.Config{Destinations: []model.Destination{tc.d}}, nil, now).Entries {
			if strings.Contains(e.Detail, "default_countrycode") {
				got = e.Detail
			}
		}
		if (got != "") != (tc.want != "") || !strings.Contains(got, "inbound numbers "+tc.want) && got != "" {
			t.Errorf("%+v: %q, want %q", tc.d, got, tc.want)
		}
	}
}

// FusionPBX keeps voicemail audio in files by default: the database then has
// the rows without any audio.
func TestVoicemailAudioInFilesIsPending(t *testing.T) {
	cfg := testConfig()
	cfg.Voicemails = []model.Voicemail{{UUID: "v1", Enabled: true, Messages: []model.VoicemailMessage{{UUID: "m1"}}}}
	cfg.VoicemailGreetings = []model.VoicemailGreeting{{UUID: "g1"}}
	got := find(t, Build(cfg, nil, now), "voicemail", StatusManualFollowUp)
	if len(got) != 1 || !strings.Contains(got[0].Detail, "2 of 2 voicemail audio file(s)") || !strings.Contains(got[0].Detail, "--voicemail") {
		t.Errorf("follow-up = %+v", got)
	}
}

func TestStreamedRecordingsAreReported(t *testing.T) {
	cfg := &model.Config{
		Dialplans: []model.Dialplan{{Name: "closed", Enabled: true, Details: []model.DialplanDetail{
			{Tag: "action", Type: "lua", Data: "streamfile.lua closed.wav", Enabled: true},
			{Tag: "action", Type: "lua", Data: "streamfile.lua bye.wav", Enabled: true}}}},
		IVRMenus: []model.IVRMenu{{Name: "main", Options: []model.IVRMenuOption{
			{Digits: "1", Action: "menu-exec-app", Param: "lua streamfile.lua hours.wav"}}}},
	}
	rows := find(t, Build(cfg, nil, now), "recordings", StatusApproximated)
	if len(rows) != 1 || !strings.HasSuffix(rows[0].Detail, `(used in dialplan "closed", IVR menu "main" option "1")`) {
		t.Errorf("rows %+v", rows)
	}
	cfg.Dialplans[0].Enabled, cfg.IVRMenus = false, nil
	for _, e := range Build(cfg, nil, now).Entries {
		if e.Feature == "recordings" {
			t.Errorf("without one: %+v", e)
		}
	}
}

func TestExtensionLanguageIsReported(t *testing.T) {
	cfg := testConfig()
	cfg.Extensions[0].Language, cfg.Extensions[0].Dialect, cfg.Extensions[0].Voice = "en", "us", "callie"
	cfg.Extensions[1].Language, cfg.Extensions[1].Dialect, cfg.Extensions[1].Voice = "fr", "fr", "amelie"
	r := Build(cfg, nil, now)
	var got []Entry
	for _, e := range find(t, r, "extensions", StatusManualFollowUp) {
		if strings.Contains(e.Detail, "extension_language") {
			got = append(got, e)
		}
	}
	if len(got) != 1 || got[0].ObjectID != "1001" || !strings.Contains(got[0].Detail, "fr/fr amelie") {
		t.Errorf("language follow-ups = %+v", got)
	}
}

func TestExtensionNetworkRestrictionIsReported(t *testing.T) {
	cfg := testConfig()
	cfg.Extensions[0].AuthACL = "providers"
	cfg.Extensions[1].CIDR = "192.0.2.0/24"
	r := Build(cfg, nil, now)
	var got []Entry
	for _, e := range find(t, r, "extensions", StatusManualFollowUp) {
		if strings.Contains(e.Detail, "per-extension network restriction") {
			got = append(got, e)
		}
	}
	if len(got) != 2 || got[0].ObjectID != "1000" || !strings.Contains(got[0].Detail, "providers") ||
		got[1].ObjectID != "1001" || !strings.Contains(got[1].Detail, "192.0.2.0/24") {
		t.Errorf("network restriction follow-ups = %+v", got)
	}
}

func TestVirtualExtensionsAreCountedNotFollowedUp(t *testing.T) {
	cfg := &model.Config{Extensions: []model.Extension{{UUID: "v", Extension: "700", Virtual: true, Enabled: true}}}
	r := Build(cfg, nil, now)
	if got := find(t, r, "extensions", StatusMigrated); len(got) != 2 || !strings.Contains(got[1].Detail, "1 virtual extension(s)") {
		t.Errorf("migrated = %+v", got)
	}
	for _, feature := range []string{"extensions", "caller_ids", "emergency_calls"} {
		if got := find(t, r, feature, StatusManualFollowUp); len(got) != 0 {
			t.Errorf("%s follow-ups for a virtual extension: %+v", feature, got)
		}
	}
}

// Nothing imports call history or contacts, so the report must not offer it:
// whoever needs them has to keep an export of the old system.
func TestHistoryAndContactsPromiseNoImport(t *testing.T) {
	for _, table := range []string{"v_xml_cdr", "v_xml_cdr_json", "v_contacts", "v_contact_users", "v_contact_groups"} {
		cfg := testConfig()
		cfg.Unmapped = []model.UnmappedRow{{Table: table, Reason: "not snapshotted (2 rows)"}}
		rows := find(t, Build(cfg, nil, now), table, StatusManualFollowUp)
		if len(rows) != 1 || !strings.Contains(rows[0].Detail, "not imported") {
			t.Errorf("%s: got %+v", table, rows)
		}
	}
}

func TestInsideMembersAreReported(t *testing.T) {
	cfg := &model.Config{
		Extensions: []model.Extension{{UUID: "a", DomainUUID: "d1", Extension: "1000", Enabled: true}},
		IVRMenus:   []model.IVRMenu{{DomainUUID: "d1", Name: "main", Extension: "700"}, {DomainUUID: "d2", Name: "other", Extension: "701"}},
		RingGroups: []model.RingGroup{
			{UUID: "g1", DomainUUID: "d1", Name: "all", Extension: "600", Enabled: true,
				Destinations: []model.RingGroupDestination{{Number: "1000"}, {Number: "601"}, {Number: "700"}, {Number: "701"}, {Number: "2165550101"}}},
			{UUID: "g2", DomainUUID: "d1", Name: "sales", Extension: "601", Enabled: true,
				Destinations: []model.RingGroupDestination{{Number: "1000"}}}},
		FollowMes: []model.FollowMe{{DomainUUID: "d1", Extension: "1000", Enabled: true, Destinations: []model.FollowMeDestination{{DestNumber: "700"}}}},
	}
	r := Build(cfg, nil, now)
	if got := find(t, r, "ring_groups", StatusNotMigratable); len(got) != 1 || got[0].ObjectID != "600-all" ||
		!strings.Contains(got[0].Detail, `ring: 700 (IVR menu "main");`) {
		t.Errorf("ring groups, not migratable: %+v", got)
	}
	if got := find(t, r, "ring_groups", StatusApproximated); !slices.ContainsFunc(got, func(e Entry) bool {
		return e.ObjectID == "600-all" && strings.HasSuffix(e.Detail, `: 601 (ring group "sales")`)
	}) {
		t.Errorf("ring groups, approximated: %+v", got)
	}
	if got := find(t, r, "follow_me", StatusNotMigratable); len(got) != 1 || got[0].ObjectID != "1000" {
		t.Errorf("follow-me: %+v", got)
	}
	cfg.FollowMes[0].Enabled = false
	if got := find(t, Build(cfg, nil, now), "follow_me", StatusNotMigratable); len(got) != 0 {
		t.Errorf("disabled follow-me reported: %+v", got)
	}
}

// A disabled call flow or conference center never runs its sounds or
// destinations, so the report's sounds and skipped/unresolved lists leave
// them out while still naming an enabled one's (#248 covered the count line
// only; eachAction and MissingSounds feed the other lists).
func TestReportSkipsDisabledCallFlowAndConferenceSounds(t *testing.T) {
	cfg := testConfig()
	cfg.CallFlows = []model.CallFlow{
		{UUID: "cf-off", Name: "night off", Enabled: false,
			FirstDestApp: "fifo", FirstDestData: "offq in",
			AltDestApp: "lua", AltDestData: "streamfile.lua off-prompt.wav"},
		{UUID: "cf-on", Name: "day on", Enabled: true,
			FirstDestApp: "fifo", FirstDestData: "onq in"},
	}
	cfg.Conferences = append(cfg.Conferences, model.Conference{
		UUID: "conf-off", Name: "disabled center", Enabled: false, Greeting: "disabled-greeting.wav",
	})
	r := Build(cfg, nil, now)
	fifoSeen := 0
	for _, e := range r.Entries {
		for _, bad := range []string{"night off", "off-prompt.wav", "disabled center", "disabled-greeting.wav"} {
			if strings.Contains(e.Detail, bad) || strings.Contains(e.ObjectID, bad) {
				t.Errorf("disabled config named in report entry (found %q): %+v", bad, e)
			}
		}
		if e.ObjectID == "fifo" && strings.Contains(e.Detail, `call flow "day on" destination`) {
			fifoSeen++
		}
	}
	if fifoSeen != 1 {
		t.Errorf("enabled flow's fifo destination reported %d times, want 1", fifoSeen)
	}
}

func TestMailboxTutorialFollowUp(t *testing.T) {
	cfg := testConfig()
	cfg.Voicemails = []model.Voicemail{
		{UUID: "v-tut", DomainUUID: "d1", Extension: "1000", Enabled: true, Tutorial: true},
		{UUID: "v-tut-off", DomainUUID: "d1", Extension: "1001", Enabled: false, Tutorial: true},
	}
	r := Build(cfg, nil, now)
	got := find(t, r, "voicemail", StatusManualFollowUp)
	if len(got) != 1 || !strings.Contains(got[0].Detail, "1 mailbox(es) have voicemail_tutorial enabled") ||
		!strings.Contains(got[0].Detail, "opens the main menu instead") {
		t.Fatalf("tutorial follow-up = %+v", got)
	}
	if approx := find(t, r, "voicemail", StatusApproximated); len(approx) != 1 || !strings.Contains(approx[0].Detail, "first-login tutorial") {
		t.Errorf("voicemail approximated = %+v", approx)
	}
}

func TestIVRInterDigitTimeoutReported(t *testing.T) {
	cfg := testConfig()
	cfg.IVRMenus = []model.IVRMenu{{UUID: "i1", Name: "main", InterDigitMS: "1500"}}
	r := Build(cfg, nil, now)
	got := find(t, r, "ivr_menus", StatusApproximated)
	if len(got) != 1 || !strings.Contains(got[0].Detail, "separate inter-digit timeout") {
		t.Fatalf("IVR approximation = %+v", got)
	}
}

func TestIVRLanguageReported(t *testing.T) {
	cfg := testConfig()
	cfg.IVRMenus = []model.IVRMenu{
		{UUID: "i-fr", Name: "French menu", Language: "fr", Dialect: "fr", Voice: "amelie"},
		{UUID: "i-en", Name: "English menu", Language: "en", Dialect: "us", Voice: "callie"},
		{UUID: "i-empty", Name: "Empty menu"},
	}
	r := Build(cfg, nil, now)
	got := find(t, r, "ivr_menus", StatusManualFollowUp)
	if len(got) != 1 || got[0].ObjectID != "French menu" || !strings.Contains(got[0].Detail, "fr/fr amelie") {
		t.Fatalf("IVR language follow-ups = %+v", got)
	}
}

func TestExtensionMissedCallEmailReported(t *testing.T) {
	cfg := testConfig()
	cfg.Extensions[0].Vars = map[string]string{"missed_call_app": "email", "missed_call_data": "alerts@example.com"}
	cfg.Extensions[2].Vars = map[string]string{"missed_call_app": "email", "missed_call_data": "alerts2@example.com"}
	cfg.Destinations = nil
	cfg.Voicemails = nil
	cfg.Queues = nil
	cfg.Gateways = nil
	cfg.Dialplans = nil
	cfg.TimeConds = nil
	cfg.IVRMenus = nil
	cfg.Recordings = nil
	cfg.ACLs = nil
	cfg.Unmapped = nil
	cfg.Warnings = nil
	r := Build(cfg, nil, now)
	got := find(t, r, "extensions", StatusManualFollowUp)
	var found []Entry
	for _, e := range got {
		if strings.Contains(e.Detail, "missed-call e-mail") {
			found = append(found, e)
		}
	}
	if len(found) != 1 || found[0].ObjectID != "1000" || !strings.Contains(found[0].Detail, "alerts@example.com") {
		t.Fatalf("missed-call follow-ups = %+v", found)
	}
	cfg.Extensions[0].Enabled = false
	if got := find(t, Build(cfg, nil, now), "extensions", StatusManualFollowUp); slices.ContainsFunc(got, func(e Entry) bool {
		return strings.Contains(e.Detail, "missed-call e-mail")
	}) {
		t.Errorf("disabled extension missed-call email reported: %+v", got)
	}
}

func TestDestinationContextReported(t *testing.T) {
	cfg := testConfig()
	cfg.Destinations = []model.Destination{
		{UUID: "d1", Number: "+12165550101", Type: "inbound", Context: "public", Enabled: true},
		{UUID: "d2", Number: "+18025550102", Type: "inbound", Context: "custom-inbound", Enabled: true},
		{UUID: "d3", Number: "+16315550104", Type: "inbound", Context: "custom-inbound", Enabled: false},
	}
	r := Build(cfg, nil, now)
	got := find(t, r, "destinations", StatusManualFollowUp)
	var custom []Entry
	for _, e := range got {
		if e.ObjectID == "+18025550102" {
			custom = append(custom, e)
		}
		if e.ObjectID == "+16315550104" {
			t.Errorf("disabled destination reported: %+v", e)
		}
		if strings.Contains(e.Detail, "+18025550102") {
			t.Errorf("custom-context destination listed in normal destination report: %+v", e)
		}
	}
	if len(custom) != 1 || !strings.Contains(custom[0].Detail, `context "custom-inbound"`) || !strings.Contains(custom[0].Detail, "public") {
		t.Fatalf("custom context entries = %+v", got)
	}
}

func TestOnlyDestinationInCustomContextReported(t *testing.T) {
	for _, context := range []string{"custom-inbound", "public@pbx.example.com", "pbx.example.com.public", "Public"} {
		cfg := testConfig()
		cfg.Destinations = []model.Destination{
			{UUID: "d1", Number: "+18025550102", Type: "inbound", Context: context, Enabled: true},
		}
		got := find(t, Build(cfg, nil, now), "destinations", StatusManualFollowUp)
		if len(got) != 1 || got[0].ObjectID != "+18025550102" || !strings.Contains(got[0].Detail, `uses context "`+context+`"`) {
			t.Errorf("%s: destinations = %+v", context, got)
		}
	}
}

func TestMailboxSMSNotificationFollowUp(t *testing.T) {
	cfg := testConfig()
	cfg.Voicemails = []model.Voicemail{
		{UUID: "v-sms", DomainUUID: "d1", Extension: "1000", Enabled: true, SMSTo: "12165550101"},
		{UUID: "v-sms-off", DomainUUID: "d1", Extension: "1001", Enabled: false, SMSTo: "12165550101"},
	}
	r := Build(cfg, nil, now)
	got := find(t, r, "voicemail", StatusManualFollowUp)
	if len(got) != 1 || !strings.Contains(got[0].Detail, "1 mailbox(es) have a voicemail_sms_to address") ||
		!strings.Contains(got[0].Detail, "voicemail/voicemail_to_sms") || !strings.Contains(got[0].Detail, "does not send SMS") {
		t.Fatalf("sms follow-up = %+v", got)
	}
}

func TestDisabledMailboxesAreNotCounted(t *testing.T) {
	off := model.Voicemail{UUID: "v-off", DomainUUID: "d1", Extension: "1001", MailTo: "b@example.com",
		Messages: []model.VoicemailMessage{{UUID: "m-off"}}}
	on := model.Voicemail{UUID: "v-on", DomainUUID: "d1", Extension: "1000", Enabled: true,
		Messages: []model.VoicemailMessage{{UUID: "m-on", MigratedURL: "https://media.example.com/m.wav"}}}
	cfg := testConfig()
	cfg.Voicemails = []model.Voicemail{off, on}
	cfg.VoicemailGreetings = []model.VoicemailGreeting{
		{UUID: "g-off", DomainUUID: "d1", GreetingID: "1", Mailbox: "1001"},
		{UUID: "g-on", DomainUUID: "d1", GreetingID: "1", Mailbox: "1000", MigratedURL: "https://media.example.com/g.wav"},
	}
	r := Build(cfg, nil, now)
	if got := find(t, r, "voicemail", StatusManualFollowUp); len(got) != 0 {
		t.Errorf("follow-ups for a disabled mailbox: %+v", got)
	}
	rows := find(t, r, "voicemail", StatusMigrated)
	if len(rows) != 1 || !strings.HasPrefix(rows[0].Detail, "1 voicemail box(es), 1 existing message(s) and 1 greeting(s)") ||
		!strings.Contains(rows[0].Detail, "all 2 audio file(s) uploaded") {
		t.Errorf("rows = %+v", rows)
	}

	cfg.Voicemails = []model.Voicemail{off}
	r = Build(cfg, nil, now)
	for _, e := range r.Entries {
		if e.Feature == "voicemail" {
			t.Errorf("reported with no enabled mailbox: %+v", e)
		}
	}
}

// An inbound destination's distinctive ring is a SIP header that VoiceML does
// not take, so the report has to say that it is gone.
func TestReportNamesLostSIPHeaders(t *testing.T) {
	cfg := testConfig()
	cfg.Dialplans = append(cfg.Dialplans, model.Dialplan{
		UUID: "p3", Name: "+12085550103", Context: "public", Enabled: true,
		Details: []model.DialplanDetail{{Tag: "action", Type: "export", Data: "sip_h_Alert-Info=ring3", Enabled: true}},
	})
	for _, e := range find(t, Build(cfg, nil, now), "dialplans", StatusNotMigratable) {
		if e.ObjectID == "SIP header Alert-Info" && strings.Contains(e.Detail, "distinctive ring") && strings.Contains(e.Detail, `dialplan "+12085550103"`) {
			return
		}
	}
	t.Error("the report does not name the Alert-Info header")
}

// The status in v_call_center_agents is the edit form's, not today's.
func TestReportNamesAgentsNotAvailable(t *testing.T) {
	cfg := testConfig()
	cfg.Queues = []model.Queue{
		{UUID: "q1", Name: "support", Extension: "7300", Agents: []model.QueueAgent{
			{UUID: "a1", Name: "zoe", Status: "Available"},
			{UUID: "a2", Name: "bob", Status: "Logged Out", PIN: "1234"},
			{UUID: "a3", Name: "cas", Status: "On Break"},
		}},
		{UUID: "q2", Name: "sales", Agents: []model.QueueAgent{{UUID: "a2", Name: "bob", Status: "Logged Out", PIN: "1234"}}},
		{UUID: "q3", Name: "ready", Agents: []model.QueueAgent{{UUID: "a4", Name: "dee"}, {UUID: "a5", Name: "eve", Status: "Available (On Demand)"}}},
		{UUID: "q4", Name: "empty"},
	}
	got := map[string]string{}
	for _, e := range find(t, Build(cfg, nil, now), "queues", StatusManualFollowUp) {
		got[e.ObjectID] = e.Detail
	}
	if len(got) != 2 {
		t.Errorf("rows for %d queues, want 2: %v", len(got), got)
	}
	support, sales := got["7300-support"], got["sales"]
	if !strings.Contains(support, "does not ring them: bob (Logged Out), cas (On Break).") || !strings.HasSuffix(support, "agent_authorized=true: cas") || strings.Contains(support, "zoe") {
		t.Errorf("support: %q", support)
	}
	if !strings.HasPrefix(sales, "nobody is available") || strings.Contains(sales, "PIN") {
		t.Errorf("sales: %q", sales)
	}
}
