package model

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseDialplanXML_TimeAttributesBecomeConditions(t *testing.T) {
	raw := `<extension name="business-hours">
	<condition wday="2-6" time-of-day="08:00-17:00">
		<action application="transfer" data="8200 XML pbx.example.com"/>
	</condition>
</extension>`
	details, _, err := ParseDialplanXML(raw)
	if err != nil {
		t.Fatal(err)
	}
	var conds []string
	for _, d := range details {
		if d.Tag == "condition" {
			conds = append(conds, d.Type+"="+d.Data)
		}
	}
	// The element carries no field: only the datetime attributes test,
	// never an always-true destination_number row.
	if strings.Join(conds, ",") != "wday=2-6,time-of-day=08:00-17:00" {
		t.Fatalf("conditions = %v", conds)
	}
}

func TestParseDialplanXML_FieldPlusTimeAttribute(t *testing.T) {
	raw := `<extension name="x"><condition field="destination_number" expression="^100$" hour="9-17" break="never">
		<action application="log" data="hi"/></condition></extension>`
	details, _, err := ParseDialplanXML(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(details) != 3 || details[0].Type != "destination_number" || details[0].BreakOn != "never" ||
		details[1].Type != "hour" || details[1].Data != "9-17" {
		t.Fatalf("details = %+v", details)
	}
}

func TestParseDialplanXML_RegexChildren(t *testing.T) {
	raw := `<extension name="any"><condition regex="any">
		<regex field="caller_id_number" expression="^1000$"/>
		<regex field="caller_id_number" expression="^1001$"/>
		<action application="hangup"/>
	</condition></extension>`
	details, _, err := ParseDialplanXML(raw)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, d := range details {
		if d.Tag == "condition" && d.Type != "" {
			n++
			if d.Regex != "any" {
				t.Errorf("regex mode lost: %+v", d)
			}
		}
	}
	if n != 2 {
		t.Fatalf("want 2 regex rows, got %d (%+v)", n, details)
	}
	if _, _, err := ParseDialplanXML(`<extension><regex field="a" expression="b"/></extension>`); err == nil {
		t.Error("stray <regex> must be an error")
	}
}

func TestBuild_DisabledDomainChildrenDropped(t *testing.T) {
	sd := snapshot(t, "5.0", map[string][]map[string]string{
		"v_domains": {
			{"domain_uuid": "d1", "domain_name": "on.example.com", "domain_enabled": "true"},
			{"domain_uuid": "d2", "domain_name": "off.example.com", "domain_enabled": "false"},
		},
		"v_extensions": {
			{"extension_uuid": "e1", "domain_uuid": "d1", "extension": "1000"},
			{"extension_uuid": "e2", "domain_uuid": "d2", "extension": "1000"},
		},
		"v_dialplans": {
			{"dialplan_uuid": "p1", "domain_uuid": "d2", "dialplan_name": "x", "dialplan_context": "off.example.com"},
		},
	})
	cfg, err := Build(sd)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Extensions) != 1 || cfg.Extensions[0].UUID != "e1" {
		t.Errorf("extensions = %+v", cfg.Extensions)
	}
	if len(cfg.Dialplans) != 0 {
		t.Errorf("dialplans of a disabled domain migrated: %+v", cfg.Dialplans)
	}
}

func TestBuild_ExtensionVarsNeverCarryPasswords(t *testing.T) {
	sd := snapshot(t, "5.0", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "pbx.example.com"}},
		"v_extensions": {{
			"extension_uuid": "e1", "domain_uuid": "d1", "extension": "1000",
			"password": "Secret12345A", "vm_password": "1234",
			"outbound_caller_id_number": "+18025550102", "user_context": "pbx.example.com",
			"forward_no_answer_enabled": "true", "forward_no_answer_destination": "1001",
		}},
	})
	cfg, _ := Build(sd)
	x := cfg.Extensions[0]
	if x.UserContext != "pbx.example.com" || x.Vars["outbound_caller_id_number"] != "+18025550102" ||
		x.Vars["forward_no_answer_destination"] != "1001" {
		t.Errorf("extension = %+v", x)
	}
	for k := range x.Vars {
		if strings.Contains(k, "password") {
			t.Errorf("vars carry %q", k)
		}
	}
}

func TestBuild_ConferenceRoomsWithMeetingPins(t *testing.T) {
	sd := snapshot(t, "4.5.11", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "pbx.example.com"}},
		"v_conference_centers": {{"conference_center_uuid": "cc1", "domain_uuid": "d1",
			"conference_center_name": "Main", "conference_center_extension": "3000"}},
		"v_conference_rooms": {{"conference_room_uuid": "r1", "domain_uuid": "d1",
			"conference_center_uuid": "cc1", "meeting_uuid": "m1", "wait_mod": "true", "mute": "true",
			"max_members": "10", "enabled": "true"}},
		"v_meetings": {{"meeting_uuid": "m1", "domain_uuid": "d1", "moderator_pin": "4321",
			"participant_pin": "1234", "enabled": "true"}},
	})
	cfg, _ := Build(sd)
	if len(cfg.Conferences) != 1 || len(cfg.Conferences[0].Rooms) != 1 {
		t.Fatalf("conferences = %+v", cfg.Conferences)
	}
	r := cfg.Conferences[0].Rooms[0]
	if r.ModeratorPIN != "4321" || r.ParticipantPIN != "1234" || !r.WaitMod || !r.Mute || r.MaxMembers != "10" {
		t.Errorf("room = %+v", r)
	}
}

func TestBuild_RegexWarnings(t *testing.T) {
	sd := snapshot(t, "5.0", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "pbx.example.com"}},
		"v_dialplans": {{"dialplan_uuid": "p1", "domain_uuid": "d1", "dialplan_name": "invalid",
			"dialplan_context": "pbx.example.com"}},
		"v_dialplan_details": {{"dialplan_uuid": "p1", "dialplan_detail_uuid": "x1",
			"dialplan_detail_tag": "condition", "dialplan_detail_type": "destination_number",
			"dialplan_detail_data": `^(?!911)(\d+$`, "dialplan_detail_group": "0"}},
	})
	cfg, _ := Build(sd)
	if len(cfg.Warnings) != 1 || !strings.Contains(cfg.Warnings[0].Detail, "not a valid regular expression") ||
		!strings.Contains(cfg.Warnings[0].Detail, "(?!911)") {
		t.Fatalf("warnings = %+v", cfg.Warnings)
	}
}

func TestBuild_AcceptsPCREOnlyExpression(t *testing.T) {
	sd := snapshot(t, "5.0", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "pbx.example.com"}},
		"v_dialplans": {{"dialplan_uuid": "p1", "domain_uuid": "d1", "dialplan_name": "lookahead",
			"dialplan_context": "pbx.example.com"}},
		"v_dialplan_details": {{"dialplan_uuid": "p1", "dialplan_detail_uuid": "x1",
			"dialplan_detail_tag": "condition", "dialplan_detail_type": "destination_number",
			"dialplan_detail_data": `^(?!911)(\d+)$`, "dialplan_detail_group": "0"}},
	})
	cfg, _ := Build(sd)
	for _, w := range cfg.Warnings {
		if w.Feature == "dialplans" {
			t.Fatalf("PCRE-only expression warned: %+v", w)
		}
	}
}

func TestBuild_UnmappedRowsScrubbed(t *testing.T) {
	sd := snapshot(t, "5.0", map[string][]map[string]string{
		"v_extensions": {{"extension": "1000", "password": "Secret12345A"}},
	})
	cfg, _ := Build(sd)
	if len(cfg.Unmapped) == 0 {
		t.Fatal("expected an unmapped row")
	}
	if got := cfg.Unmapped[0].Fields["password"]; got != "[redacted]" {
		t.Errorf("password field = %q", got)
	}
}

func TestStripSecrets(t *testing.T) {
	cfg := &Config{
		Extensions: []Extension{{UUID: "e1", Password: "Secret12345A"}},
		Gateways:   []Gateway{{UUID: "g1", Password: "gwpass"}},
		Voicemails: []Voicemail{{UUID: "v1", Password: "1234"}},
		Unmapped:   []UnmappedRow{{Table: "v_x"}},
	}
	out := StripSecrets(cfg)
	if HasSecrets(out) || out.Unmapped != nil || !out.Meta.SecretsStripped {
		t.Errorf("stripped = %+v", out)
	}
	if out.Extensions[0].Password != "" || out.Gateways[0].Password != "" {
		t.Error("extension and gateway passwords must be stripped")
	}
	// Voicemail PINs are kept: the *97 retrieval path checks them, exactly
	// like conference/call-flow PINs.
	if out.Voicemails[0].Password != "1234" {
		t.Errorf("voicemail PIN must be kept for retrieval, got %q", out.Voicemails[0].Password)
	}
	if cfg.Extensions[0].Password == "" {
		t.Error("StripSecrets mutated its input")
	}
}

// The runtime document's contract: secrets the call path does not need are
// gone, also from the settings, and every PIN it checks survives.
func TestRuntimeDocumentContract(t *testing.T) {
	cfg := &Config{
		Domains: []Domain{{UUID: "d1", Name: "pbx.example.com", Settings: map[string]string{
			"domain/time_zone/name":                 "America/New_York",
			"global.email/smtp_password/text":       "HUNTER-smtp",
			"provision/http_auth_password/array":    "HUNTER-prov",
			"global.speech/api_key/text":            "HUNTER-key",
			"global.voicemail/message_order/text":   "desc",
			"global.server/billing_auth_token/text": "HUNTER-token",
		}}},
		Extensions: []Extension{{UUID: "e1", Password: "HUNTER-ext"}},
		Devices: []Device{{UUID: "dev", Password: "HUNTER-dev", Lines: []DeviceLine{{Password: "HUNTER-line"}},
			Settings: []DeviceSetting{{Subcategory: "admin_password", Name: "text", Value: "HUNTER-admin"}, {Name: "ntp_server_primary", Value: "ntp"}}}},
		DeviceProfiles: []DeviceProfile{{UUID: "p", Settings: []DeviceSetting{{Name: "http_auth_password", Value: "HUNTER-prof"}}}},
		Gateways:       []Gateway{{UUID: "g1", Password: "HUNTER-gw"}},
		Unmapped:       []UnmappedRow{{Table: "v_x", Reason: "HUNTER-raw"}},
		Voicemails:     []Voicemail{{UUID: "v1", Password: "PIN-vm"}},
		CallFlows:      []CallFlow{{UUID: "c1", PinNumbers: "PIN-flow"}},
		Conferences:    []Conference{{UUID: "c", Rooms: []ConferenceRoom{{UUID: "r1", ModeratorPIN: "PIN-mod", ParticipantPIN: "PIN-part"}}}},
		Queues:         []Queue{{UUID: "q", Agents: []QueueAgent{{UUID: "a", PIN: "PIN-agent"}}}},
		PINNumbers:     []PINNumber{{UUID: "n1", PIN: "PIN-number"}},
	}
	before, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !HasSecrets(cfg) {
		t.Error("the source document is not recognized as secret")
	}
	path := filepath.Join(t.TempDir(), "runtime.json")
	if err := Save(path, StripSecrets(cfg)); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if HasSecrets(got) {
		t.Error("HasSecrets is true for a stripped document")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "HUNTER") {
		t.Errorf("secret left in the runtime document: %s", raw)
	}
	for _, keep := range []string{"PIN-vm", "PIN-flow", "PIN-mod", "PIN-part", "PIN-number", "PIN-agent", "America/New_York", "desc", "ntp_server_primary"} {
		if !strings.Contains(string(raw), keep) {
			t.Errorf("%s is missing", keep)
		}
	}
	if after, _ := json.Marshal(cfg); string(after) != string(before) {
		t.Error("StripSecrets changed its input")
	}
	for name, c := range map[string]*Config{
		"domain setting":  {Domains: cfg.Domains},
		"device setting":  {Devices: []Device{{Settings: cfg.Devices[0].Settings}}},
		"profile setting": {DeviceProfiles: cfg.DeviceProfiles},
	} {
		if !HasSecrets(c) {
			t.Errorf("%s not detected", name)
		}
	}
}

func TestSaveIsPrivateAndAtomic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ir.json")
	if err := Save(path, &Config{}); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", st.Mode().Perm())
	}
}

func TestDestinationE164(t *testing.T) {
	cases := map[Destination]string{
		{Number: "8025550102"}:              "+18025550102",
		{Number: "18025550102"}:             "+18025550102",
		{Number: "8025550102", Prefix: "1"}: "+18025550102",
		{Number: "+18025550102"}:            "+18025550102",
		{Number: `^\+?1?(8025550102)$`}:     "",
		{Number: "1000"}:                    "",
	}
	for d, want := range cases {
		if got := d.E164(); got != want {
			t.Errorf("E164(%+v) = %q, want %q", d, got, want)
		}
	}
}

func TestScopedName(t *testing.T) {
	if got := ScopedName("PBX.Example.com", "Sales Queue"); got != "pbx-example-com--sales-queue" {
		t.Errorf("ScopedName = %q", got)
	}
	if a, b := ScopedName("a.example.com", "sales"), ScopedName("b.example.com", "sales"); a == b {
		t.Error("scoped names collide across domains")
	}
	if got := ScopedName(strings.Repeat("x", 80), "y"); len(got) > 64 {
		t.Errorf("len = %d", len(got))
	}
}

func TestBuild_VoicemailOptionsSortedByOrder(t *testing.T) {
	sd := snapshot(t, "5.0", map[string][]map[string]string{
		"v_domains":    {{"domain_uuid": "d1", "domain_name": "example.com"}},
		"v_voicemails": {{"voicemail_uuid": "v1", "domain_uuid": "d1", "voicemail_id": "1000"}},
		"v_voicemail_options": {
			{"voicemail_uuid": "v1", "voicemail_option_digits": "2", "voicemail_option_action": "menu-exec-app", "voicemail_option_param": "transfer 22", "voicemail_option_order": "20"},
			{"voicemail_uuid": "v1", "voicemail_option_digits": "3", "voicemail_option_action": "menu-exec-app", "voicemail_option_param": "transfer 33", "voicemail_option_order": "5"},
			{"voicemail_uuid": "v1", "voicemail_option_digits": "4", "voicemail_option_action": "menu-exec-app", "voicemail_option_param": "transfer 44", "voicemail_option_order": ""},
			{"voicemail_uuid": "v1", "voicemail_option_digits": "1", "voicemail_option_action": "menu-exec-app", "voicemail_option_param": "transfer 11", "voicemail_option_order": "5"},
		},
	})
	cfg, err := Build(sd)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, o := range cfg.Voicemails[0].Options {
		got = append(got, o.Digits+"@"+o.Order)
	}
	want := []string{"3@5", "1@5", "2@20", "4@"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("options order = %v, want %v", got, want)
	}
}

func TestBuildWarnsOfAnInvalidVoicemailOptionPattern(t *testing.T) {
	option := func(box, digits string) map[string]string {
		return map[string]string{"voicemail_uuid": box, "voicemail_option_digits": digits,
			"voicemail_option_action": "menu-exec-app", "voicemail_option_param": "transfer 1001 XML example.com"}
	}
	cfg, err := Build(snapshot(t, "5.0", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "example.com"}},
		"v_voicemails": {{"voicemail_uuid": "v1", "domain_uuid": "d1", "voicemail_id": "1000"},
			{"voicemail_uuid": "v2", "domain_uuid": "d1", "voicemail_id": "1002", "voicemail_enabled": "false"}},
		"v_voicemail_options": {option("v1", "1"), option("v1", `^(\d+)$`), option("v1", `^(\d+$`), option("v2", `^(\d+$`)},
	}))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, w := range cfg.Warnings {
		if w.Feature == "voicemail" {
			got = append(got, w.Detail)
		}
	}
	if len(got) != 1 || !strings.Contains(got[0], `voicemail "1000" option digits "^(\\d+$"`) {
		t.Errorf("warnings: %q", got)
	}
}
