package runtime

import (
	"strings"
	"testing"
	"time"

	"fusionpbx-migration/internal/model"
)

func vmCallerCall(dest, ext string) *Call {
	c := call()
	c.DestinationNumber = dest
	c.Context = "pbx.example.com" // feature codes live in the domain context
	if ext != "" {
		c.Caller = &model.Extension{UUID: "e-" + ext, DomainUUID: "d1", Extension: ext, VoicemailUUID: "v1"}
		c.CallerIDNumber = ext
	}
	return c
}

func vmBox(messages ...model.VoicemailMessage) model.Voicemail {
	return model.Voicemail{
		UUID: "v1", DomainUUID: "d1", Extension: "1000",
		Password: "1234", Enabled: true, Messages: messages,
	}
}

func vmDialplan() []model.Dialplan {
	return []model.Dialplan{{
		UUID: "dp", DomainUUID: "d1", Context: "pbx.example.com", Order: "10", Enabled: true,
		Details: []model.DialplanDetail{
			detail("0", "condition", "destination_number", `^\*97$`, ""),
			detail("0", "action", "lua", "voicemail.lua", ""),
		},
	}}
}

func vmInterp(t *testing.T, cfg *model.Config) *Interpreter {
	t.Helper()
	in := New(cfg)
	in.Now = func() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC) }
	in.DefaultLocation = time.UTC
	return in
}

func TestVoicemailRetrieval_PINPromptAndMenu(t *testing.T) {
	cfg := &model.Config{
		Domains:    []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans:  vmDialplan(),
		Voicemails: []model.Voicemail{vmBox(model.VoicemailMessage{UUID: "m1", CallerNumber: "+12165285911", CreatedEpoch: "1733750000", MediaFile: "media/m1.wav", Status: ""})},
	}
	in := vmInterp(t, cfg)

	// *97 from extension 1000 (internal): straight to the PIN prompt.
	got := string(in.RunVoice(vmCallerCall("*97", "1000"), ""))
	if !strings.Contains(got, "Please enter your pin number") {
		t.Fatalf("PIN prompt:\n%s", got)
	}

	// Correct PIN → main menu with the message count.
	got = string(in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "1234"))
	if !strings.Contains(got, "You have 1 new messages.") || !strings.Contains(got, "press 1") {
		t.Fatalf("main menu:\n%s", got)
	}

	// "1" → play the new message + options.
	got = string(in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "1"))
	if !strings.Contains(got, "Message received") || !strings.Contains(got, "press 3") || !strings.Contains(got, "press 7") {
		t.Fatalf("message play:\n%s", got)
	}
}

func TestVoicemailRetrieval_WrongPIN(t *testing.T) {
	cfg := &model.Config{
		Domains:    []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans:  vmDialplan(),
		Voicemails: []model.Voicemail{vmBox()},
	}
	in := vmInterp(t, cfg)
	in.RunVoice(vmCallerCall("*97", "1000"), "")

	got := string(in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "0000"))
	if !strings.Contains(got, "Please enter your pin number") {
		t.Fatalf("wrong PIN should re-prompt:\n%s", got)
	}
	got = string(in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "0000"))
	if !strings.Contains(got, "Please enter your pin number") {
		t.Fatalf("second wrong PIN should re-prompt:\n%s", got)
	}
	got = string(in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "0000"))
	if !strings.Contains(got, "Authentication failed") || !strings.Contains(got, "Hangup") {
		t.Fatalf("third wrong PIN should fail auth and hang up:\n%s", got)
	}
}

func TestVoicemailRetrieval_ExternalCallerPromptsForID(t *testing.T) {
	cfg := &model.Config{
		Domains:    []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans:  vmDialplan(),
		Voicemails: []model.Voicemail{vmBox()},
	}
	in := vmInterp(t, cfg)

	// External caller (no Caller) → prompt for the extension, then PIN.
	got := string(in.RunVoice(vmCallerCall("*97", ""), ""))
	if !strings.Contains(got, "Please enter your extension number") {
		t.Fatalf("external caller should prompt for mailbox id:\n%s", got)
	}
	got = string(in.RunVoicemailDigits(vmCallerCall("*97", ""), "1000"))
	if !strings.Contains(got, "Please enter your pin number") {
		t.Fatalf("after mailbox id, PIN prompt:\n%s", got)
	}
}

func TestVoicemailRetrieval_DeleteHidesMessage(t *testing.T) {
	cfg := &model.Config{
		Domains:   []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans: vmDialplan(),
		Voicemails: []model.Voicemail{vmBox(
			model.VoicemailMessage{UUID: "m1", CallerNumber: "+12165285911", Status: ""},
			model.VoicemailMessage{UUID: "m2", CallerNumber: "+12165280911", Status: ""},
		)},
	}
	in := vmInterp(t, cfg)
	in.RunVoice(vmCallerCall("*97", "1000"), "")
	in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "1234")
	in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "1")

	// Delete the first message → advance to the second (not back to menu).
	got := string(in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "3"))
	if !strings.Contains(got, "+12165280911") {
		t.Fatalf("after delete, should play the second message:\n%s", got)
	}

	// The deleted message is hidden: back to menu, then "1" shows 0 new.
	in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "*") // exit to menu
	got = string(in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "1"))
	if strings.Contains(got, "You have 2 new messages") {
		t.Fatalf("deleted message must be hidden:\n%s", got)
	}
}
