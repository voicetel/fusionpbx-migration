package runtime

import (
	"reflect"
	"testing"

	"fusionpbx-migration/internal/model"
)

func lampConfig() *model.Config {
	return &model.Config{
		Domains:   []model.Domain{{UUID: "d1", Name: "pbx.example.com"}, {UUID: "d2", Name: "other.example.com"}},
		Dialplans: vmDepositDialplan(),
		Voicemails: []model.Voicemail{
			vmBox(model.VoicemailMessage{UUID: "m1"}, model.VoicemailMessage{UUID: "m2", Status: "saved"}, model.VoicemailMessage{UUID: "m3", Status: "deleted"}),
			{UUID: "v2", DomainUUID: "d1", Extension: "1001", Enabled: true},
			{UUID: "v3", DomainUUID: "d1", Extension: "1002", Messages: []model.VoicemailMessage{{UUID: "m4"}}},
		},
		Extensions: []model.Extension{
			{UUID: "x1", DomainUUID: "d1", Extension: "1000"},
			{UUID: "x2", DomainUUID: "d1", Extension: "1001"},
			{UUID: "x3", DomainUUID: "d1", Extension: "1002"},                                // disabled mailbox
			{UUID: "x4", DomainUUID: "d1", Extension: "alice", NumberAlias: "1000"},          // the alias has the mailbox
			{UUID: "x5", DomainUUID: "d1", Extension: "1003", MWIAccount: "1000"},            // no mailbox of its own
			{UUID: "x6", DomainUUID: "d1", Extension: "1001", MWIAccount: "1000@$${domain}"}, // the MWI account before its own
			{UUID: "x7", DomainUUID: "d2", Extension: "1000", MWIAccount: "1000@PBX.example.com"},
			{UUID: "x8", DomainUUID: "d1", Extension: "1001", MWIAccount: "9999"}, // no such mailbox: its own
			{UUID: "x9", DomainUUID: "d1", Extension: "1004"},                     // no mailbox
			{UUID: "virtual", DomainUUID: "d1", Extension: "1000"},                // no credential
		},
		Provisioned: model.Provisioned{
			SIPDomainSids: map[string]string{"d1": "SD1", "d2": "SD2"},
			Extensions: map[string]string{"x1": "u1", "x2": "u2", "x3": "u3", "x4": "u4", "x5": "u5",
				"x6": "u6", "x7": "u7", "x8": "u8", "x9": "u9"},
		},
	}
}

func TestMessageCounts(t *testing.T) {
	in := vmInterp(t, lampConfig())
	want := []MessageCount{
		{"SD1", "u1", 1, 1}, {"SD1", "u2", 0, 0}, {"SD1", "u3", 0, 0}, {"SD1", "u4", 1, 1},
		{"SD1", "u5", 1, 1}, {"SD1", "u6", 1, 1}, {"SD2", "u7", 1, 1}, {"SD1", "u8", 0, 0},
	}
	if got := in.MessageCounts(); !reflect.DeepEqual(got, want) {
		t.Fatalf("counts:\n got %v\nwant %v", got, want)
	}
}

// Leaving, taking back, saving and deleting a message all change the counts
// and say so.
func TestMessageCountsFollowCalls(t *testing.T) {
	in := vmInterp(t, lampConfig())
	changes := 0
	in.OnMessages = func() { changes++ }
	expect := func(step string, fresh, saved int) {
		t.Helper()
		if got := in.MessageCounts()[0]; got.New != fresh || got.Saved != saved {
			t.Errorf("%s: %d new, %d saved; want %d, %d", step, got.New, got.Saved, fresh, saved)
		}
		if changes == 0 {
			t.Errorf("%s: nobody was told", step)
		}
		changes = 0
	}
	vmDeposit(t, in, RecordResult{SID: "RE1", URL: "https://api.example.com/RE1", Duration: "7"})
	expect("deposit", 2, 1)
	in.RunVoicemailDigits(vmDepositCall(), "7")
	expect("taken back by the caller", 1, 1)

	e := &exec{in: in, call: vmDepositCall()}
	e.vmSetStatus("m1", "saved")
	expect("saved", 0, 2)
	e.vmDelete("m2")
	expect("deleted", 0, 1)
}
