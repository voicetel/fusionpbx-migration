package report

import (
	"strings"
	"testing"
	"time"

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
			{UUID: "e1", Extension: "1000", Password: "pw", Enabled: true},
			{UUID: "e2", Extension: "1001", Enabled: true}, // no password
			{UUID: "e3", Extension: "1002", Password: "pw", Enabled: false},
		},
		Dialplans: []model.Dialplan{
			{UUID: "p1", Context: "public", Enabled: true},
			{UUID: "p2", Context: "default", Enabled: true},
		},
		TimeConds: []model.TimeCondition{{UUID: "t1"}},
		IVRMenus:  []model.IVRMenu{{UUID: "i1"}},
		Queues: []model.Queue{
			{UUID: "q1", Name: "support", Extension: "7300", Strategy: "longest-idle-agent"},
		},
		Voicemails: []model.Voicemail{{UUID: "v1"}},
		Gateways:   []model.Gateway{{UUID: "g1"}},
		Recordings: []model.Recording{{UUID: "r1"}},
		ACLs: []model.AccessControl{
			{UUID: "a1", Name: "domains", Type: "deny", Nodes: []string{"allow 203.0.113.0/24", "deny 198.51.100.0/24"}},
		},
		Unmapped: []model.UnmappedRow{
			{Table: "v_extensions", UUID: "e9", Fields: map[string]string{"extension": "broken"}, Reason: "missing extension_uuid"},
			{Table: "v_users", Reason: "table not modeled (12 rows)"},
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
	r := Build(testConfig(), now)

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
	if len(fu) != 1 || fu[0].ObjectID != "1001" {
		t.Errorf("passwordless follow-up = %+v", fu)
	}
	// Queues: strategy approximation noted.
	q := find(t, r, "queues", StatusMigrated)
	if len(q) != 1 || !strings.Contains(q[0].Detail, "longest-idle-agent") || q[0].ObjectID != "7300-support" {
		t.Errorf("queue entry = %+v", q)
	}
	// ACL: allow migrated, deny manual follow-up.
	if len(find(t, r, "access_controls", StatusMigrated)) != 1 {
		t.Error("missing ACL migrated entry")
	}
	deny := find(t, r, "access_controls", StatusManualFollowUp)
	if len(deny) != 1 || !strings.Contains(deny[0].Detail, "1 deny node(s)") {
		t.Errorf("ACL deny entry = %+v", deny)
	}
	// GAP features.
	if len(find(t, r, "voicemail", StatusNotMigratable)) != 1 {
		t.Error("voicemail must be not-migratable")
	}
	if len(find(t, r, "gateways", StatusManualFollowUp)) != 1 {
		t.Error("gateways must be manual follow-up")
	}
	// Unmapped: row-level follow-up, known gap table, unknown table.
	rowFU := find(t, r, "v_extensions", StatusManualFollowUp)
	if len(rowFU) != 1 || rowFU[0].ObjectID != "e9" {
		t.Errorf("unmapped row entry = %+v", rowFU)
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
		Queues:       map[string]string{"q1": "QU00000000000000000000000000000001"},
		ACLs:         map[string]string{"a1": "IA00000000000000000000000000000001"},
		PhoneNumbers: map[string]string{"+16313530000": "PN00000000000000000000000000000001"},
	}
	r := Build(cfg, now)

	dom := find(t, r, "domains", StatusMigrated)
	if len(dom) != 1 || strings.Contains(dom[0].Detail, "planned") ||
		!strings.Contains(dom[0].Detail, "pbx-example-com.vml.voice.tel") {
		t.Errorf("domains entry = %+v", dom)
	}
	q := find(t, r, "queues", StatusMigrated)
	if len(q) != 1 || !strings.Contains(q[0].Detail, "QU00000000000000000000000000000001") {
		t.Errorf("queue entry = %+v", q)
	}
	pn := find(t, r, "phone_numbers", StatusMigrated)
	if len(pn) != 1 || pn[0].ObjectID != "+16313530000" {
		t.Errorf("phone entry = %+v", pn)
	}
}

func TestBuildExecutedMissingQueueSid(t *testing.T) {
	cfg := testConfig()
	cfg.Provisioned = model.Provisioned{AccountSid: "AC00000000000000000000000000000001"}
	r := Build(cfg, now)

	if len(find(t, r, "queues", StatusMigrated)) != 0 {
		t.Error("a queue with no sid after --execute must not report migrated")
	}
	fu := find(t, r, "queues", StatusManualFollowUp)
	if len(fu) != 1 || !strings.Contains(fu[0].Detail, "1 of 1") {
		t.Errorf("queue follow-up = %+v", fu)
	}
}

func TestTextRendering(t *testing.T) {
	r := Build(testConfig(), now)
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
	txt := Build(cfg, now).Text()
	if !strings.Contains(txt, "WARNING") {
		t.Error("out-of-range version must warn")
	}
}
