package runtime

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
	in.BaseURL = "https://runtime.invalid" // callback URLs, like the verify harness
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
	if !strings.Contains(got, "You have 1 new message.") || !strings.Contains(got, "press 1") {
		t.Fatalf("main menu:\n%s", got)
	}

	// "1" → play the new message + options.
	got = string(in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "1"))
	if !strings.Contains(got, "New message number 1.") || !strings.Contains(got, "From 1 2 1 6 5 2 8 5 9 1 1.") || !strings.Contains(got, "press 7") {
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

	// Silence: asked three times, then let go.
	in = vmInterp(t, cfg)
	in.RunVoice(vmCallerCall("*97", ""), "")
	for i := 1; i <= 3; i++ {
		got = string(in.RunVoicemailDigits(vmCallerCall("*97", ""), ""))
		if asks := strings.Contains(got, "<Gather"); asks != (i < 3) {
			t.Fatalf("after %d timeouts:\n%s", i, got)
		}
	}
	if !strings.Contains(got, "<Hangup/>") {
		t.Errorf("the call goes on:\n%s", got)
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
	got := string(in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "7"))
	if !strings.Contains(got, "Message deleted.") || !strings.Contains(got, "1 2 1 6 5 2 8 0 9 1 1") {
		t.Fatalf("after delete, should play the second message:\n%s", got)
	}

	// The deleted message is hidden: back to menu, then "1" shows 0 new.
	in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "*") // exit to menu
	got = string(in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "1"))
	if strings.Contains(got, "You have 2 new messages") {
		t.Fatalf("deleted message must be hidden:\n%s", got)
	}
	// A migrated message is still in runtime.json, so its override stays.
	in.toggles.mu.Lock()
	status := in.toggles.Voicemail["m1"]
	in.toggles.mu.Unlock()
	if status != "deleted" {
		t.Fatalf("migrated message status = %q, want deleted", status)
	}
}

func TestVoicemailDeletePrunesEarlierDeletedIndexEntries(t *testing.T) {
	cfg := &model.Config{
		Domains:    []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans:  vmDepositDialplan(),
		Voicemails: []model.Voicemail{vmBox()},
	}
	in := vmInterp(t, cfg)
	vmDeposit(t, in, RecordResult{SID: "REold", URL: "https://api.example.com/Recordings/REold"})
	// State written by an earlier runtime: the index entry is still there
	// beside the "deleted" override.
	in.toggles.mu.Lock()
	in.toggles.Voicemail["REold"] = "deleted"
	in.toggles.Voicemail["m1"] = "deleted" // a migrated message's override
	in.toggles.mu.Unlock()
	vmDeposit(t, in, RecordResult{SID: "REnew", URL: "https://api.example.com/Recordings/REnew"})

	in.RunVoice(vmCallerCall("*97", "1000"), "")
	in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "1234")
	got := string(in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "1"))
	if !strings.Contains(got, "REnew") || strings.Contains(got, "REold") {
		t.Fatalf("only the new message should be listed:\n%s", got)
	}
	if got := string(in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "7")); !strings.Contains(got, "Message deleted.") {
		t.Fatalf("delete failed: %s", got)
	}

	in.toggles.mu.Lock()
	defer in.toggles.mu.Unlock()
	if in.toggles.VoicemailIndex["REold"] != nil || in.toggles.Voicemail["REold"] != "" {
		t.Error("REold, deleted at an unknown time, was not pruned")
	}
	if e := in.toggles.VoicemailIndex["REnew"]; e == nil || !e.Deleted.Equal(in.Now()) || in.toggles.Voicemail["REnew"] != "deleted" {
		t.Errorf("REnew must stay for the grace period: %+v", e)
	}
	if in.toggles.Voicemail["m1"] != "deleted" {
		t.Errorf("migrated message status was removed: %v", in.toggles.Voicemail)
	}
}

// The entry of a deleted message goes 30 days later, at the next message.
func TestVoicemailDeletedEntryIsKept30Days(t *testing.T) {
	in := vmInterp(t, vmDepositConfig(nil))
	start := in.Now()
	vmDeposit(t, in, RecordResult{SID: "RE1", URL: "https://api.example.com/Recordings/RE1"})
	press, _ := checkMail(in)
	press("7")
	for _, step := range []struct {
		after time.Duration
		next  string
		kept  bool
	}{{vmDeletedKept - time.Second, "RE2", true}, {vmDeletedKept, "RE3", false}} {
		in.Now = func() time.Time { return start.Add(step.after) }
		vmDeposit(t, in, RecordResult{SID: step.next, URL: "https://api.example.com/Recordings/" + step.next})
		_, entry := in.toggles.VoicemailIndex["RE1"]
		_, status := in.toggles.Voicemail["RE1"]
		if entry != step.kept || status != step.kept {
			t.Errorf("after %s: entry %v, status %v, want %v", step.after, entry, status, step.kept)
		}
		if _, got := checkMail(in); strings.Contains(got, "RE1") {
			t.Errorf("after %s the deleted message plays: %s", step.after, got)
		}
	}
}

// A key pressed in a call that listed the message earlier does not bring it
// back, and a second deletion does not start the 30 days again.
func TestVoicemailDeletedStaysDeleted(t *testing.T) {
	in := vmInterp(t, vmDepositConfig(nil))
	vmDeposit(t, in, RecordResult{SID: "RE1", URL: "https://api.example.com/Recordings/RE1"})
	deleted := in.Now()
	e := &exec{in: in, call: vmDepositCall()}
	e.vmDelete("RE1")
	in.Now = func() time.Time { return deleted.Add(time.Hour) }
	e.vmSave("RE1")
	e.vmDelete("RE1")
	if s, entry := in.toggles.Voicemail["RE1"], in.toggles.VoicemailIndex["RE1"]; s != "deleted" || entry == nil || !entry.Deleted.Equal(deleted) {
		t.Errorf("status %q, entry %+v", s, entry)
	}
}

func TestVoicemailStateFileKeepsRecentlyDeleted(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state.json")
	ago := func(d time.Duration) string { return time.Now().Add(-d).Format(time.RFC3339) }
	raw := `{"voicemail_messages": {"REa": "deleted", "REb": "deleted"}, "voicemail_index": {
    "REa": {"sid": "REa", "box_uuid": "v1", "domain_uuid": "d1", "deleted": "` + ago(24*time.Hour) + `"},
    "REb": {"sid": "REb", "box_uuid": "v1", "domain_uuid": "d1", "deleted": "` + ago(vmDeletedKept+time.Hour) + `"}}}`
	if err := os.WriteFile(state, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	in := vmInterp(t, vmDepositConfig(nil))
	if err := in.UseStateFile(state); err != nil {
		t.Fatal(err)
	}
	if in.toggles.VoicemailIndex["REa"] == nil || in.toggles.VoicemailIndex["REb"] != nil {
		t.Errorf("index = %v", in.toggles.VoicemailIndex)
	}
}

func TestVoicemailStateFileDropsEarlierDeletedIndexEntries(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state.json")
	raw := `{
  "call_flow_status": {},
  "follow_me_enabled": {},
  "voicemail_messages": {"REold": "deleted", "RElive": "saved", "m1": "deleted"},
  "voicemail_index": {
    "REold": {"sid": "REold", "box_uuid": "v1", "domain_uuid": "d1"},
    "RElive": {"sid": "RElive", "box_uuid": "v1", "domain_uuid": "d1"}
  }
}`
	if err := os.WriteFile(state, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	in := vmInterp(t, vmDepositConfig(nil))
	if err := in.UseStateFile(state); err != nil {
		t.Fatalf("UseStateFile: %v", err)
	}
	in.toggles.mu.Lock()
	defer in.toggles.mu.Unlock()
	if _, ok := in.toggles.VoicemailIndex["REold"]; ok {
		t.Error("previously deleted index entry was loaded")
	}
	if in.toggles.VoicemailIndex["RElive"] == nil {
		t.Error("live index entry was dropped")
	}
	if _, ok := in.toggles.Voicemail["REold"]; ok {
		t.Error("previously deleted index status was loaded")
	}
	if in.toggles.Voicemail["RElive"] != "saved" || in.toggles.Voicemail["m1"] != "deleted" {
		t.Errorf("statuses = %v", in.toggles.Voicemail)
	}
}

// vmDepositDialplan is the extension dialplan half of a deposit: dial 1000
// and fall through to its mailbox.
func vmDepositDialplan() []model.Dialplan {
	return append(vmDialplan(), model.Dialplan{
		UUID: "dp-vm1000", DomainUUID: "d1", Context: "pbx.example.com", Order: "20", Enabled: true,
		Details: []model.DialplanDetail{
			detail("0", "condition", "destination_number", "^1000$", ""),
			detail("0", "action", "answer", "", ""),
			detail("0", "action", "voicemail", "default pbx.example.com 1000", ""),
		},
	})
}

// vmDepositCall dials extension 1000 as an outside caller.
func vmDepositCall() *Call {
	c := call()
	c.DestinationNumber = "1000"
	c.Context = "pbx.example.com"
	c.CallerIDNumber = "+12165280000"
	return c
}

// vmDeposit emits the mailbox <Record> on a deposit call and files the
// recording through its action callback.
func vmDeposit(t *testing.T, in *Interpreter, rec RecordResult) {
	t.Helper()
	got := string(in.RunVoice(vmDepositCall(), ""))
	for _, want := range []string{"<Record", `maxLength="300"`, `playBeep="true"`, "Record your message"} {
		if !strings.Contains(got, want) {
			t.Fatalf("deposit should offer the mailbox <Record> (%q):\n%s", want, got)
		}
	}
	if _, err := in.Handle(Request{
		Endpoint: EndpointDial, Call: vmDepositCall(),
		DialCallStatus: "", RecordingSid: rec.SID, RecordingURL: rec.URL,
		RecordingDuration: rec.Duration, TranscriptionText: rec.Transcription,
	}); err != nil {
		t.Fatalf("deposit action callback rejected: %v", err)
	}
}

func TestVoicemailDeposit_FilesNewMessage(t *testing.T) {
	cfg := &model.Config{
		Domains:    []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans:  vmDepositDialplan(),
		Voicemails: []model.Voicemail{vmBox()},
	}
	in := vmInterp(t, cfg)

	url := "https://api.example.com/2010-04-01/Accounts/ACxxx/Recordings/REaaaaaaa"
	vmDeposit(t, in, RecordResult{SID: "REaaaaaaa", URL: url, Duration: "7"})

	in.toggles.mu.Lock()
	n := len(in.toggles.VoicemailIndex)
	entry := in.toggles.VoicemailIndex["REaaaaaaa"]
	in.toggles.mu.Unlock()
	if n != 1 || entry == nil {
		t.Fatalf("deposit should file one index entry, got %d", n)
	}
	if entry.URL != url || entry.BoxUUID != "v1" || entry.DomainUUID != "d1" || entry.CallerNumber != "+12165280000" {
		t.Fatalf("index entry fields wrong: %+v", entry)
	}
	if entry.Created.IsZero() {
		t.Fatalf("index entry should carry the deposit time")
	}
}

func TestVoicemailDeposit_NoRecordingNotIndexed(t *testing.T) {
	cfg := &model.Config{
		Domains:    []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans:  vmDepositDialplan(),
		Voicemails: []model.Voicemail{vmBox()},
	}
	in := vmInterp(t, cfg)
	// The caller stayed silent: the action callback carries no recording.
	vmDeposit(t, in, RecordResult{})
	in.toggles.mu.Lock()
	n := len(in.toggles.VoicemailIndex)
	in.toggles.mu.Unlock()
	if n != 0 {
		t.Fatalf("a deposit with no recording must not be indexed, got %d", n)
	}
}

func TestVoicemailRetrieval_NewMessageListedAndPlayed(t *testing.T) {
	cfg := &model.Config{
		Domains:    []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans:  vmDepositDialplan(),
		Voicemails: []model.Voicemail{vmBox(model.VoicemailMessage{UUID: "m1", CallerNumber: "+12165285911", CreatedEpoch: "1733750000", Status: ""})},
	}
	in := vmInterp(t, cfg)
	url := "https://api.example.com/2010-04-01/Accounts/ACxxx/Recordings/REnew0000"
	vmDeposit(t, in, RecordResult{SID: "REnew0000", URL: url, Duration: "9"})

	// *97: two messages now (the migrated one and the new one), oldest first.
	in.RunVoice(vmCallerCall("*97", "1000"), "")
	in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "1234")
	got := string(in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "1"))
	if !strings.Contains(got, "From 1 2 1 6 5 2 8 5 9 1 1") {
		t.Fatalf("the migrated message (older) is listed first:\n%s", got)
	}
	// Next (#) → the new message plays from its platform recording URL.
	got = string(in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "#"))
	if !strings.Contains(got, "<Play>"+url+"</Play>") {
		t.Fatalf("the new message should play its platform recording URL:\n%s", got)
	}
	if !strings.Contains(got, "From 1 2 1 6 5 2 8 0 0 0 0") {
		t.Fatalf("the new message intro says the depositing caller:\n%s", got)
	}
}

func TestVoicemailTranscription_FilesIntoIndex(t *testing.T) {
	cfg := &model.Config{
		Domains:    []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans:  vmDepositDialplan(),
		Voicemails: []model.Voicemail{vmBox()},
	}
	in := vmInterp(t, cfg)
	vmDeposit(t, in, RecordResult{SID: "REtrans001", URL: "", Duration: "5"})

	// The transcription arrives on its own request after the deposit call
	// ended (the session is gone by then).
	got := string(in.RunVMTranscript(vmDepositCall(), "REtrans001", "Call me back when you can.", "completed"))
	if !strings.Contains(got, "<Response/>") && !strings.Contains(got, "<Response>") {
		t.Fatalf("transcribeCallback response should be an empty document:\n%s", got)
	}

	in.toggles.mu.Lock()
	text := in.toggles.VoicemailIndex["REtrans001"].Transcription
	in.toggles.mu.Unlock()
	if text != "Call me back when you can." {
		t.Fatalf("transcription should be filed into the index, got %q", text)
	}

	// A failed transcription is not stored; playback falls back to the note.
	// A failed transcription does not overwrite a completed one.
	_ = in.RunVMTranscript(vmDepositCall(), "REtrans001", "", "failed")
	in.toggles.mu.Lock()
	text = in.toggles.VoicemailIndex["REtrans001"].Transcription
	in.toggles.mu.Unlock()
	if text != "Call me back when you can." {
		t.Fatalf("a failed transcription must not overwrite the completed one, got %q", text)
	}

	// The message has no media URL: *97 speaks the transcription instead.
	in.RunVoice(vmCallerCall("*97", "1000"), "")
	in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "1234")
	got = string(in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "1"))
	if !strings.Contains(got, "Transcription: Call me back when you can.") {
		t.Fatalf("*97 should speak the filed transcription:\n%s", got)
	}
}

func TestVoicemailNewMessage_SaveAndDelete(t *testing.T) {
	cfg := &model.Config{
		Domains:    []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans:  vmDepositDialplan(),
		Voicemails: []model.Voicemail{vmBox()},
	}
	in := vmInterp(t, cfg)
	url := "https://api.example.com/2010-04-01/Accounts/ACxxx/Recordings/REsave0001"
	vmDeposit(t, in, RecordResult{SID: "REsave0001", URL: url})

	// Save it from the *97 message options.
	in.RunVoice(vmCallerCall("*97", "1000"), "")
	in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "1234")
	in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "1")
	got := string(in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "2"))
	if !strings.Contains(got, "You have 1 saved message.") || !strings.Contains(got, "You have 0 new messages.") {
		t.Fatalf("saving moves the message to the saved list:\n%s", got)
	}

	// Delete from the saved list hides it (the platform recording stays).
	in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "2")
	got = string(in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "7"))
	if !strings.Contains(got, "You have 0 saved messages") {
		t.Fatalf("deleting hides the message:\n%s", got)
	}
	in.toggles.mu.Lock()
	_, kept := in.toggles.VoicemailIndex["REsave0001"]
	status := in.toggles.Voicemail["REsave0001"]
	in.toggles.mu.Unlock()
	if !kept || status != "deleted" {
		t.Fatalf("a deleted message keeps its entry for the grace period (index=%v status=%q)", kept, status)
	}
}

func TestVoicemailIndex_PersistsAcrossRestart(t *testing.T) {
	state := t.TempDir() + "/state.json"
	cfg := &model.Config{
		Domains:    []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans:  vmDepositDialplan(),
		Voicemails: []model.Voicemail{vmBox()},
	}
	in := vmInterp(t, cfg)
	if err := in.UseStateFile(state); err != nil {
		t.Fatalf("state file: %v", err)
	}
	url := "https://api.example.com/2010-04-01/Accounts/ACxxx/Recordings/REpersist0"
	vmDeposit(t, in, RecordResult{SID: "REpersist0", URL: url})

	// A restart: fresh interpreter, same state file.
	in2 := vmInterp(t, cfg)
	if err := in2.UseStateFile(state); err != nil {
		t.Fatalf("reload state file: %v", err)
	}
	in2.RunVoice(vmCallerCall("*97", "1000"), "")
	in2.RunVoicemailDigits(vmCallerCall("*97", "1000"), "1234")
	got := string(in2.RunVoicemailDigits(vmCallerCall("*97", "1000"), "1"))
	if !strings.Contains(got, "<Play>"+url+"</Play>") {
		t.Fatalf("the indexed message must survive a restart:\n%s", got)
	}
}

func TestVoicemailMessageOrder_SettingDesc(t *testing.T) {
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com", Settings: map[string]string{
			"voicemail/message_order/text": "desc",
		}}},
		Dialplans:  vmDepositDialplan(),
		Voicemails: []model.Voicemail{vmBox(model.VoicemailMessage{UUID: "m1", CallerNumber: "+12165285911", CreatedEpoch: "1733750000", Status: ""})},
	}
	in := vmInterp(t, cfg)
	url := "https://api.example.com/2010-04-01/Accounts/ACxxx/Recordings/REdesc000"
	vmDeposit(t, in, RecordResult{SID: "REdesc000", URL: url})

	in.RunVoice(vmCallerCall("*97", "1000"), "")
	in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "1234")
	got := string(in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "1"))
	// message_order=desc: the new message (today) is played first.
	if !strings.Contains(got, "<Play>"+url+"</Play>") {
		t.Fatalf("message_order=desc should list the newest message first:\n%s", got)
	}
}

// TestVoicemailConcurrentDepositTranscribeAndRetrieval hammers the mailbox
// from several calls at once — deposits, transcription callbacks and *97
// menu reads share only the toggle state, so any read of the shared maps or
// entries outside the lock trips the race detector here (the Go runtime's
// concurrent-map fatal would take the whole process down).
func TestVoicemailConcurrentDepositTranscribeAndRetrieval(t *testing.T) {
	cfg := &model.Config{
		Domains:    []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans:  vmDepositDialplan(),
		Voicemails: []model.Voicemail{vmBox()},
	}
	in := vmInterp(t, cfg)

	const rounds = 40
	var wg sync.WaitGroup
	for i := 0; i < rounds; i++ {
		sid := fmt.Sprintf("RE%06d", i)
		// Depositor call: <Record> action callback files a new message.
		wg.Add(1)
		go func(n int, sid string) {
			defer wg.Done()
			c := vmDepositCall()
			c.CallSid = fmt.Sprintf("CA-deposit-%d", n)
			in.RunVoice(c, "")
			_, _ = in.Handle(Request{
				Endpoint: EndpointDial, Call: c,
				RecordingSid: sid, RecordingURL: "https://api.example.com/Recordings/" + sid,
				RecordingDuration: "6",
			})
		}(i, sid)
		// Transcription for a message that may or may not exist yet.
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			c := vmDepositCall()
			c.CallSid = fmt.Sprintf("CA-trans-%d", n)
			in.RunVMTranscript(c, fmt.Sprintf("RE%06d", n%rounds), "callback text", "completed")
		}(i)
		// A *97 caller browsing the mailbox.
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			c := vmCallerCall("*97", "1000")
			c.CallSid = fmt.Sprintf("CA-vmcheck-%d", n)
			in.RunVoice(c, "")
			in.RunVoicemailDigits(c, "1234")
			in.RunVoicemailDigits(c, "1")
		}(i)
	}
	wg.Wait()

	in.toggles.mu.Lock()
	n := len(in.toggles.VoicemailIndex)
	in.toggles.mu.Unlock()
	if n != rounds {
		t.Fatalf("every deposit should be filed, got %d of %d", n, rounds)
	}
}

func TestVMMessages_EqualTimesKeepOneOrder(t *testing.T) {
	const epoch = "1733750000"
	for _, order := range []string{"", "desc"} {
		cfg := vmDepositConfig(func(c *model.Config) {
			c.Domains[0].Settings = map[string]string{"voicemail/message_order/text": order}
			c.Voicemails[0].Messages = []model.VoicemailMessage{
				{UUID: "z", CreatedEpoch: epoch}, {UUID: "a", CreatedEpoch: epoch}, {UUID: "m", CreatedEpoch: epoch},
			}
		})
		in := vmInterp(t, cfg)
		box := &cfg.Voicemails[0]
		created, _ := vmEpochTime(epoch)
		for _, key := range []string{"RE3", "RE1", "RE5", "RE2", "RE4"} {
			in.toggles.VoicemailIndex[key] = &VMIndexEntry{SID: key, DomainUUID: box.DomainUUID, BoxUUID: box.UUID, Created: created}
		}
		e := &exec{in: in, sn: in.snap(), call: &Call{DomainUUID: box.DomainUUID}}
		for range 20 {
			var got []string
			for _, m := range e.vmMessages(box, "") {
				got = append(got, m.Key)
			}
			if s := strings.Join(got, " "); s != "z a m RE1 RE2 RE3 RE4 RE5" {
				t.Fatalf("order %q: %s", order, s)
			}
		}
	}
}

func TestVoicemailCallbacks_Stale(t *testing.T) {
	in := vmInterp(t, &model.Config{
		Domains:    []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Extensions: []model.Extension{{UUID: "x1", DomainUUID: "d1", Extension: "1000", Enabled: true}},
		Voicemails: []model.Voicemail{vmBox()},
		Dialplans:  vmDialplan(),
	})
	c := func() *Call { return vmCallerCall("*97", "1000") }
	in.RunVoice(c(), "")
	if got := body(cb(in, EndpointVM, c(), "seq=1", "0000")); !strings.Contains(got, "seq=2") {
		t.Fatalf("not asked again: %s", got)
	}
	if got := body(cb(in, EndpointVM, c(), "seq=1", "1234")); strings.Contains(got, "new messages") {
		t.Errorf("the first prompt answered the second: %s", got)
	}
}

func TestVoicemailDeposit_KeysAndRecordingSeq(t *testing.T) {
	cfg := vmDepositConfig(func(c *model.Config) {
		c.Voicemails[0].Options = []model.VoicemailOption{{Digits: "0", Action: "menu-exec-app", Param: "transfer 1001 XML x"}}
	})
	for query, want := range map[string]string{"seq=1": "transfer_to=1001", "seq=2": "<Hangup/>"} {
		in := vmInterp(t, cfg)
		if got := body(in.RunVoice(vmDepositCall(), "")); !strings.Contains(got, "/vm?seq=1") || !strings.Contains(got, "seq=2") {
			t.Fatalf("prompt: %s", got)
		}
		if got := body(cb(in, EndpointVM, vmDepositCall(), query, "0")); !strings.Contains(got, want) {
			t.Errorf("keys with %s: %s, want %s", query, got, want)
		}
	}
	// A key without an option goes on to the recording; that one is filed.
	in := vmInterp(t, cfg)
	in.RunVoice(vmDepositCall(), "")
	if got := body(cb(in, EndpointVM, vmDepositCall(), "seq=1", "5")); !strings.Contains(got, "<Record ") {
		t.Fatalf("no recording: %s", got)
	}
	if got := body(cb(in, EndpointVM, vmDepositCall(), "seq=1", "0")); strings.Contains(got, "transfer_to") {
		t.Errorf("a late key took the caller from the recording: %s", got)
	}
}

func TestVoicemailRetrieval_UnknownOrDisabledMailboxHangsUpSilently(t *testing.T) {
	disabled := vmBox()
	disabled.Enabled = false
	cfg := &model.Config{
		Domains:   []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans: vmDialplan(),
		Voicemails: []model.Voicemail{
			disabled,
			{UUID: "v2", DomainUUID: "d1", Extension: "1001", Password: "5678", Enabled: true},
		},
	}
	in := vmInterp(t, cfg)

	// External caller enters an unknown mailbox id: hang up with no sound.
	in.RunVoice(vmCallerCall("*97", ""), "")
	if got := string(in.RunVoicemailDigits(vmCallerCall("*97", ""), "7777")); !strings.Contains(got, "<Hangup/>") || strings.Contains(got, "<Say>") {
		t.Errorf("unknown mailbox: %s", got)
	}
	// A disabled mailbox does the same.
	in.RunVoice(vmCallerCall("*97", ""), "")
	if got := string(in.RunVoicemailDigits(vmCallerCall("*97", ""), "1000")); !strings.Contains(got, "<Hangup/>") || strings.Contains(got, "<Say>") {
		t.Errorf("disabled mailbox: %s", got)
	}
	// A dialplan check of an explicit mailbox id that is unknown also hangs
	// up with no sound.
	cfg.Dialplans = []model.Dialplan{{
		UUID: "dp", DomainUUID: "d1", Context: "pbx.example.com", Order: "10", Enabled: true,
		Details: []model.DialplanDetail{
			detail("0", "condition", "destination_number", `^\*97$`, ""),
			detail("0", "action", "set", "voicemail_action=check", ""),
			detail("0", "action", "set", "voicemail_id=9999", ""),
			detail("0", "action", "lua", "voicemail.lua", ""),
		},
	}}
	in = vmInterp(t, cfg)
	if got := string(in.RunVoice(vmCallerCall("*97", ""), "")); !strings.Contains(got, "<Hangup/>") || strings.Contains(got, "<Say>") {
		t.Errorf("explicit unknown mailbox: %s", got)
	}
}
