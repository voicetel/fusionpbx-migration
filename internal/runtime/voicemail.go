package runtime

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"fusionpbx-migration/internal/model"
)

// enabledVoicemail finds a mailbox that takes calls.
func (e *exec) enabledVoicemail(id string) *model.Voicemail {
	if box := e.findVoicemail(e.call.DomainUUID, id); box != nil && box.Enabled {
		return box
	}
	return nil
}

// actVoicemailApp runs FusionPBX's voicemail script. The stock dialplans say
// what they want in variables before "lua app.lua voicemail" (900_voicemail,
// 310_send_to_voicemail, 330_vmain_user, …), and index.lua reads only those
// while a call is up, not its arguments:
//
//	voicemail_action      save (take a message) or check (listen to messages)
//	voicemail_id          the mailbox; without one, check asks for it
//	voicemail_authorized  "true" skips the PIN for the caller's own mailbox
//
// The old voicemail.lua without an action listens to the caller's mailbox.
func (e *exec) actVoicemailApp(data string) {
	action, _ := e.vars.Get("voicemail_action")
	id, _ := e.vars.Get("voicemail_id")
	id = strings.TrimSpace(id)
	if id != "" && strings.Trim(id, "0123456789") != "" {
		// A user that is not a number has its mailbox at the number alias.
		if x := e.findExtension(e.call.DomainUUID, id); x != nil && x.NumberAlias != "" {
			id = x.NumberAlias
		}
	}
	switch action = strings.ToLower(strings.TrimSpace(action)); {
	case action == "save":
		box := e.enabledVoicemail(id)
		if box == nil {
			// index.lua takes no message either; the dialplan goes on unless
			// the caller is to be told.
			e.note("voicemail: %q has no enabled mailbox; no message taken", id)
			if isTrue(e.setting("voicemail/not_found_message/boolean")) {
				e.add(Pause(1))
				e.add(Say(phraseText["vm-no_answer_no_vm"], "", ""))
				e.hangup()
			}
			return
		}
		if e.vmDivert(box) {
			return
		}
		e.voicemailDeposit(box)
	case action == "check" && id == "":
		e.voicemailLogin(nil, false)
	case action == "check":
		box := e.enabledVoicemail(id)
		if box == nil {
			e.note("voicemail: %q has no enabled mailbox", id)
			e.hangup()
			return
		}
		authorized, _ := e.vars.Get("voicemail_authorized")
		own := e.call.Caller != nil && (id == e.call.Caller.Extension || id == e.call.Caller.NumberAlias)
		e.voicemailLogin(box, authorized == "true" && own)
	case action == "" && strings.Contains(strings.ToLower(data), "voicemail.lua"):
		var box *model.Voicemail
		if x := e.call.Caller; x != nil {
			if box = e.enabledVoicemail(x.Extension); box == nil {
				box = e.enabledVoicemail(x.VoicemailUUID)
			}
		}
		e.voicemailLogin(box, false)
	default:
		e.note("lua script %q: voicemail_action %q does nothing during a call; skipped", data, action)
	}
}

// voicemailLogin starts the voicemail-checking flow (check_password →
// main_menu → listen_to_recording) as a TwiML <Gather> state machine: the
// voicemail app a Twilio customer writes, using <Say>/<Play>/<Gather>. It
// asks for the mailbox when box is nil, then for the PIN unless the caller
// is authorized already.
func (e *exec) voicemailLogin(box *model.Voicemail, authorized bool) {
	e.sess.Pending = &pending{Kind: "voicemail"}
	if box == nil {
		e.sess.Pending.VMStage = "id"
		e.vmGather(Say("Please enter your extension number, followed by the pound key.", "", ""))
		return
	}
	e.sess.Pending.Ref = box.UUID
	if authorized {
		e.vmMenu(box)
		return
	}
	e.sess.Pending.VMStage = "pin"
	e.vmGather(Say("Please enter your pin number, followed by the pound key.", "", ""))
}

// vmMaxTimeouts is index.lua's max_timeouts and max_tries.
const vmMaxTimeouts = 3

// resumeVoicemail handles the voicemail <Gather> callback for the current
// stage, or that of the <Record> of a greeting. An empty Digits is a timeout.
func (e *exec) resumeVoicemail(seq, digits string, rec RecordResult) {
	p := e.sess.Pending
	digits = strings.TrimSpace(digits)
	if p != nil && p.Kind == "resume" && p.RecordBox != "" && seqIs(seq, p.KeySeq) {
		e.vmDepositDigits(p, digits)
		return
	}
	if p == nil || p.Kind != "voicemail" || !e.seqOK(seq) {
		e.note("digits do not match the pending voicemail prompt (seq %q); hanging up", seq)
		e.hangup()
		return
	}
	if p.VMStage == "id" {
		e.vmResolveID(digits)
		return
	}
	box := e.findVoicemail(e.call.DomainUUID, p.Ref)
	if box == nil {
		e.hangup()
		return
	}
	if e.vmAdvancedStage(box, digits, rec) {
		return
	}
	switch p.VMStage {
	case "pin":
		e.vmCheckPIN(box, digits)
	case "menu":
		e.vmMenuSelect(box, digits)
	case "message":
		e.vmMessageOption(box, digits)
	case "forward":
		e.vmForward(box, digits)
	case "forwarded":
		e.vmForwarded(box, digits)
	case "recorded":
		e.vmRecorded(box, digits)
	}
}

// vmGather asks for a number that ends with "#"; vmKey asks for one key
// ("#" is itself an answer when finish is empty). The prompt verbs are the
// <Gather>'s children, so a key interrupts them.
func (e *exec) vmGather(prompts ...*Verb) { e.vmAsk(20, 5, "#", prompts) }

func (e *exec) vmKey(finish string, prompts ...*Verb) { e.vmAsk(1, 3, finish, prompts) }

func (e *exec) vmAsk(digits, timeout int, finish string, prompts []*Verb) {
	action, seq := e.callbackURL(EndpointVM, nil)
	g := Gather().NumDigits(digits).Timeout(timeout).FinishOnKey(finish).Input("dtmf")
	if action != "" {
		g.Action(action).Method("POST")
	}
	g.Add(prompts...)
	e.add(g.Verb())
	if action == "" {
		e.note("voicemail retrieval: runtime base URL not configured; digits cannot be collected")
		e.stop = true
		return
	}
	e.add(Redirect(action))
	e.sess.Pending.Seq = seq
	e.block = true
}

// vmResolveID turns an entered mailbox id into the box (external callers).
func (e *exec) vmResolveID(digits string) {
	if digits == "" {
		if e.sess.Pending.Timeouts++; e.sess.Pending.Timeouts >= vmMaxTimeouts {
			e.vmGoodbye()
			return
		}
		e.vmGather(Say("Please enter your extension number, followed by the pound key.", "", ""))
		return
	}
	box := e.findVoicemail(e.call.DomainUUID, digits)
	if box == nil || !box.Enabled {
		// check_password.lua: an invalid or disabled voicemail_uuid hangs up
		// with no sound (return session:hangup()).
		e.hangup()
		return
	}
	e.sess.Pending.Ref = box.UUID
	e.sess.Pending.VMStage, e.sess.Pending.Timeouts = "pin", 0
	e.vmGather(Say("Please enter your pin number, followed by the pound key.", "", ""))
}

// vmCheckPIN verifies the mailbox PIN (voicemail_password, kept in the
// runtime document because this path checks it, like conference/call-flow
// PINs). Three wrong attempts hang up.
func (e *exec) vmCheckPIN(box *model.Voicemail, digits string) {
	p := e.sess.Pending
	if digits != "" && box.Password == digits {
		e.vmMenu(box)
		return
	}
	e.playMedia(&e.verbs, "phrase:voicemail_fail_auth")
	if p.VMTries++; p.VMTries >= vmMaxTimeouts {
		e.vmGoodbye()
		return
	}
	e.vmGather(Say("Please enter your pin number, followed by the pound key.", "", ""))
}

// vmMenu is main_menu.lua: the message counts, then the choices. The deletion
// queue is not offered.
func (e *exec) vmMenu(box *model.Voicemail) {
	p := e.sess.Pending
	p.VMStage, p.VMTries = "menu", 0
	newMsgs, saved := len(e.vmMessages(box, "")), len(e.vmMessages(box, "saved"))
	prompts := []*Verb{Say(vmCount(newMsgs, "new"), "", ""), Say(vmCount(saved, "saved"), "", "")}
	if newMsgs > 0 {
		prompts = append(prompts, Say("To listen to new messages, press 1.", "", ""))
	}
	if saved > 0 {
		prompts = append(prompts, Say("To listen to saved messages, press 2.", "", ""))
	}
	prompts = append(prompts, Say("For advanced options, press 5.", "", ""), Say("To exit, press star.", "", ""))
	e.vmKey("#", prompts...)
}

func vmCount(n int, kind string) string {
	if n == 1 {
		return "You have 1 " + kind + " message."
	}
	return fmt.Sprintf("You have %d %s messages.", n, kind)
}

// vmMenuSelect routes the main-menu digit. The third wrong or missing answer
// in a row ends the call.
func (e *exec) vmMenuSelect(box *model.Voicemail, digits string) {
	switch digits {
	case "1":
		e.vmList(box, "")
	case "2":
		e.vmList(box, "saved")
	case "5":
		e.sess.Pending.Timeouts = 0
		e.vmAdvanced()
	case "0":
		e.vmMenu(box)
	case "*":
		e.vmGoodbye()
	default:
		p := e.sess.Pending
		if p.Timeouts++; p.Timeouts >= vmMaxTimeouts {
			e.vmGoodbye()
			return
		}
		e.vmMenu(box)
	}
}

func (e *exec) vmGoodbye() {
	e.playMedia(&e.verbs, "phrase:voicemail_goodbye")
	e.hangup()
}

// vmMsg is one message in the *97 list: a migrated FusionPBX message or a
// post-migration recording filed into the mailbox's index. Key is the
// status-override key (message uuid, or the platform RecordingSid).
type vmMsg struct {
	Key           string
	SID           string    // the platform recording, if it is one
	Created       time.Time // zero when the source has no timestamp
	CallerNumber  string
	IntroURL      string // introduction recorded when the message was forwarded
	URL           string // playable media URL ("" when the audio is not reachable)
	Transcription string
}

// vmList loads the chosen kind (new/saved) into the pending state and plays
// the first message.
func (e *exec) vmList(box *model.Voicemail, kind string) {
	p := e.sess.Pending
	p.Timeouts = 0
	msgs := e.vmMessages(box, kind)
	if len(msgs) == 0 {
		e.vmMenu(box)
		return
	}
	p.VMList = make([]string, len(msgs))
	for i, m := range msgs {
		p.VMList[i] = m.Key
	}
	p.VMIndex, p.VMKind = 0, kind
	e.vmPlay(box)
}

// vmPlay is listen_to_recording.lua: the message number, the caller and the
// time, the message, then its options. A key pressed meanwhile is an answer.
func (e *exec) vmPlay(box *model.Voicemail) {
	p := e.sess.Pending
	m := e.vmView(box, p.VMList[p.VMIndex])
	if m == nil {
		e.vmAdvance(box)
		return
	}
	kind := "New"
	if p.VMKind == "saved" {
		kind = "Saved"
	}
	prompts := []*Verb{Say(fmt.Sprintf("%s message number %d.", kind, p.VMIndex+1), "", "")}
	callerAfter, dateAfter := e.vmSayAfter("message_caller_id_number", "vm_say_caller_id_number"), e.vmSayAfter("message_date_time", "vm_say_date_time")
	prompts = append(prompts, e.vmEnvelope(m, !callerAfter, !dateAfter)...)

	// The message audio: migrated messages play their media-store URL,
	// post-migration messages the platform recording's, which the platform
	// fetches with the call's own account (a VoiceML change). Without a
	// URL the transcription is spoken, or the no-audio note.
	if m.IntroURL != "" {
		prompts = append(prompts, Play(m.IntroURL))
	}
	switch {
	case m.URL != "":
		prompts = append(prompts, Play(m.URL))
	case m.Transcription != "":
		prompts = append(prompts, Say("Transcription: "+m.Transcription, "", ""))
	default:
		prompts = append(prompts, Say("This message has no audio.", "", ""))
	}
	prompts = append(prompts, e.vmEnvelope(m, callerAfter, dateAfter)...)
	p.VMTries = 0
	e.vmOptions(m, prompts...)
}

// vmSayAfter reports whether a part of the envelope is said after the
// message: the setting decides, then the channel variable.
func (e *exec) vmSayAfter(setting, variable string) bool {
	v := e.setting("voicemail/" + setting + "/text")
	if v == "" {
		v, _ = e.vars.Get(variable)
	}
	return v == "after" || v == "last"
}

// vmEnvelope says who left the message and when.
func (e *exec) vmEnvelope(m *vmMsg, caller, date bool) []*Verb {
	var out []*Verb
	if caller && m.CallerNumber != "" {
		out = append(out, Say("From "+spell(m.CallerNumber)+".", "", ""))
	}
	if date && !m.Created.IsZero() {
		out = append(out, Say(m.Created.In(e.location()).Format("Monday, January 2, 3:04 PM")+".", "", ""))
	}
	return out
}

// spell separates the characters of a number so that they are read one by
// one (FreeSWITCH's "name_spelled").
func spell(s string) string {
	s = strings.TrimPrefix(strings.TrimSpace(s), "+")
	return strings.Join(strings.Split(s, ""), " ")
}

// vmOptions asks what to do with the message, after the given prompts. Email
// is not offered: neither the runtime nor the platform sends mail.
func (e *exec) vmOptions(m *vmMsg, before ...*Verb) {
	e.sess.Pending.VMStage = "message"
	prompts := append(before,
		Say("To listen to the recording, press 1.", "", ""),
		Say("To save the recording, press 2.", "", ""),
		Say("For the caller and the time of the message, press 3.", "", ""))
	if m.CallerNumber != "" {
		prompts = append(prompts, Say("To return the call, press 5.", "", ""))
	}
	e.vmKey("", append(prompts,
		Say("To delete the recording, press 7.", "", ""),
		Say("To forward this message, press 8.", "", ""))...)
}

// vmMessageOption handles the key pressed for a message. "#" leaves it as it
// is; an unknown key, or no key after three prompts, saves it.
func (e *exec) vmMessageOption(box *model.Voicemail, digits string) {
	p := e.sess.Pending
	key := p.VMList[p.VMIndex]
	m := e.vmView(box, key)
	if m == nil {
		e.vmAdvance(box)
		return
	}
	switch digits {
	case "1":
		e.vmPlay(box)
	case "3":
		p.VMTries = 0
		e.vmOptions(m, append(e.vmEnvelope(m, true, true), Pause(1))...)
	case "5":
		if m.CallerNumber == "" {
			e.vmOptions(m)
			return
		}
		e.vmSetStatus(key, "saved")
		e.actTransfer(m.CallerNumber + " XML " + e.call.Context)
	case "0":
		e.vmSetStatus(key, "saved")
		e.actTransfer("0 XML " + e.call.Context)
	case "7":
		e.vmDelete(key)
		e.vmAdvance(box)
	case "8":
		p.VMStage, p.VMTries = "forward", 0
		e.vmForwardPrompt()
	case "9":
		e.vmOptions(m, Say("Messages cannot be emailed from here.", "", ""))
	case "*":
		p.Timeouts = 0
		e.vmMenu(box)
	case "#":
		e.vmAdvance(box)
	case "":
		if p.VMTries++; p.VMTries < vmMaxTimeouts {
			e.vmOptions(m)
			return
		}
		e.vmSave(key)
		e.vmAdvance(box)
	default:
		e.vmSave(key)
		e.vmAdvance(box)
	}
}

func (e *exec) vmSave(key string) {
	e.vmSetStatus(key, "saved")
	e.add(Say("Message saved.", "", ""))
}

// vmDelete hides the message from *97 for good. The index entry of a
// post-cutover message stays for vmDeletedKept and is then dropped, so that the
// toggles document does not grow with every message ever deleted; a migrated
// message stays in runtime.json, so its "deleted" status is kept. The platform
// Recording is left in place: destroying a customer recording is an owner
// decision, and migrated messages' IR audio is not the runtime's to delete
// either.
func (e *exec) vmDelete(key string) {
	now := e.in.Now()
	err := e.in.toggles.change(func(t *toggleState) {
		t.pruneDeletedIndex(now)
		if entry := t.VoicemailIndex[key]; entry != nil && entry.Deleted.IsZero() {
			cp := *entry
			cp.Deleted = now
			t.VoicemailIndex[key] = &cp
		}
		t.Voicemail[key] = "deleted"
	})
	if err != nil {
		e.note("voicemail: persist deleted message: %v", err)
	}
	e.in.messagesChanged()
	e.add(Say("Message deleted.", "", ""))
}

func (e *exec) vmForwardPrompt() {
	e.vmGather(Say("Enter the extension you wish to forward to, followed by the pound key.", "", ""))
}

// vmForward files the message in another mailbox too (forward_to_extension).
// The new introduction FusionPBX offers to record is not.
func (e *exec) vmForward(box *model.Voicemail, digits string) {
	p := e.sess.Pending
	key := p.VMList[p.VMIndex]
	m := e.vmView(box, key)
	if m == nil {
		e.vmAdvance(box)
		return
	}
	to := e.enabledVoicemail(digits)
	if to == nil {
		if digits != "" {
			e.playMedia(&e.verbs, "phrase:voicemail_invalid_extension")
		}
		if p.VMTries++; p.VMTries < vmMaxTimeouts {
			e.vmForwardPrompt()
			return
		}
		p.VMTries = 0
		e.vmOptions(m)
		return
	}
	recording, _, _ := strings.Cut(key, "@")
	e.vmFile(recording+"@"+to.UUID, &VMIndexEntry{
		SID: m.SID, IntroURL: m.IntroURL, URL: m.URL, BoxUUID: to.UUID, DomainUUID: to.DomainUUID,
		CallerNumber: m.CallerNumber, Created: m.Created, Transcription: m.Transcription,
	})
	p.VMStage = "forwarded"
	e.vmKey("#", Say("Message forwarded.", "", ""),
		Say("To delete the message, press 1.", "", ""),
		Say("To save the message, press 2.", "", ""))
}

// vmForwarded settles the message that was forwarded: 1 deletes it.
func (e *exec) vmForwarded(box *model.Voicemail, digits string) {
	p := e.sess.Pending
	if key := p.VMList[p.VMIndex]; digits == "1" {
		e.vmDelete(key)
	} else {
		e.vmSave(key)
	}
	e.vmAdvance(box)
}

// vmAdvance moves to the next message, or back to the main menu.
func (e *exec) vmAdvance(box *model.Voicemail) {
	p := e.sess.Pending
	p.VMIndex++
	if p.VMIndex >= len(p.VMList) {
		e.vmMenu(box)
		return
	}
	e.vmPlay(box)
}

// vmSetStatus persists a message's status to the state file. One that another
// call deleted meanwhile stays deleted.
func (e *exec) vmSetStatus(uuid, status string) {
	if err := e.in.toggles.change(func(t *toggleState) {
		if t.Voicemail[uuid] != "deleted" {
			t.Voicemail[uuid] = status
		}
	}); err != nil {
		e.note("voicemail: persist message status: %v", err)
	}
	e.in.messagesChanged()
}

// vmSnapshot returns a private copy of the persisted voicemail state: the
// status-override map and the message index are both copied under the lock
// (entries included), so the *97 flow reads a stable image while another
// call deposits a message, saves/deletes one, or files a transcription.
// Reading the shared maps after unlocking would be a data race — the Go
// runtime fatal for a concurrent map access is unrecoverable and takes
// every live call on the process down.
func (in *Interpreter) vmSnapshot() (map[string]string, map[string]*VMIndexEntry) {
	in.toggles.mu.Lock()
	defer in.toggles.mu.Unlock()
	overrides := make(map[string]string, len(in.toggles.Voicemail))
	for k, v := range in.toggles.Voicemail {
		overrides[k] = v
	}
	index := make(map[string]*VMIndexEntry, len(in.toggles.VoicemailIndex))
	for k, entry := range in.toggles.VoicemailIndex {
		if entry != nil {
			cp := *entry
			index[k] = &cp
		}
	}
	return overrides, index
}

// vmMessages returns the mailbox's messages of the given kind ("" = new,
// "saved" = saved), skipping deleted ones, merging the two sources:
//
//   - migrated FusionPBX messages (v_voicemail_messages rows), and
//   - post-migration messages: recordings callers left through the mailbox's
//     <Record> since cutover, filed into the index by the deposit callback.
//
// Both lists run through voicemail.lua's order (message_count.lua):
// ORDER BY created_epoch <message_order>, where the voicemail/message_order
// setting ("desc") is read domain-first then from the global defaults, and
// empty — the FusionPBX default — is ascending, oldest first. The sort is
// stable: on equal timestamps migrated messages come first, in the IR's row
// order, then the indexed ones by key. The runtime's persisted status override
// wins for both sources: "deleted" hides, "saved" files under the saved
// list, absent leaves the IR's static status for migrated messages and "new"
// for indexed ones.
func (e *exec) vmMessages(box *model.Voicemail, kind string) []*vmMsg {
	overrides, index := e.in.vmSnapshot()
	status := func(key, static string) bool { return vmStatus(overrides, key, static) == kind }

	out := make([]*vmMsg, 0, len(box.Messages)+len(index))
	for i := range box.Messages {
		m := &box.Messages[i]
		if !status(m.UUID, m.Status) {
			continue
		}
		msg := &vmMsg{
			Key:           m.UUID,
			CallerNumber:  strings.TrimSpace(m.CallerNumber),
			IntroURL:      strings.TrimSpace(m.IntroURL),
			URL:           strings.TrimSpace(m.MigratedURL),
			Transcription: strings.TrimSpace(m.Transcription),
		}
		if t, ok := vmEpochTime(m.CreatedEpoch); ok {
			msg.Created = t
		}
		out = append(out, msg)
	}

	for _, key := range slices.Sorted(maps.Keys(index)) {
		entry := index[key]
		if entry == nil || entry.DomainUUID != box.DomainUUID || entry.BoxUUID != box.UUID {
			continue
		}
		if !status(key, "") {
			continue
		}
		out = append(out, &vmMsg{
			Key:           key,
			SID:           entry.SID,
			Created:       entry.Created,
			CallerNumber:  strings.TrimSpace(entry.CallerNumber),
			IntroURL:      entry.IntroURL,
			URL:           strings.TrimSpace(entry.URL),
			Transcription: entry.Transcription,
		})
	}

	// voicemail.lua: ORDER BY created_epoch <message_order>.
	desc := e.vmMessageOrderDesc()
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Created.Equal(out[j].Created) {
			return false
		}
		if desc {
			return out[i].Created.After(out[j].Created)
		}
		return out[i].Created.Before(out[j].Created)
	})
	return out
}

// vmStatus is a message's status: "" (new), "saved" or "deleted". What was
// chosen by phone wins over the static status of a migrated message.
func vmStatus(overrides map[string]string, key, static string) string {
	s, ok := overrides[key]
	if !ok {
		s = strings.ToLower(strings.TrimSpace(static))
	}
	if s != "saved" && s != "deleted" {
		return ""
	}
	return s
}

// vmMessageOrderDesc reads voicemail/message_order: "desc" is newest first,
// anything else the ascending default.
func (e *exec) vmMessageOrderDesc() bool {
	return strings.EqualFold(e.setting("voicemail/message_order/text"), "desc")
}

// setting reads a FusionPBX setting: the domain's, then the default.
func (e *exec) setting(key string) string {
	if d := e.sn.domainsByUUID[e.call.DomainUUID]; d != nil {
		if v := strings.TrimSpace(d.Settings[key]); v != "" {
			return v
		}
	}
	return strings.TrimSpace(e.sn.global[key])
}

// vmView resolves a list key to its message, searching both kinds.
func (e *exec) vmView(box *model.Voicemail, key string) *vmMsg {
	for _, kind := range []string{"", "saved"} {
		for _, m := range e.vmMessages(box, kind) {
			if m.Key == key {
				return m
			}
		}
	}
	return nil
}

// vmEpochTime parses a FusionPBX created_epoch (unix seconds).
func vmEpochTime(s string) (time.Time, bool) {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || n <= 0 {
		return time.Time{}, false
	}
	return time.Unix(n, 0), true
}

// vmTranscript handles the voicemail <Record>'s transcribeCallback request:
// the transcription text is filed into the mailbox index entries of its
// recording (the mailbox's own and any copies). The deposit call is
// typically already over, so no per-call session is touched; the request is
// signature-verified by the HTTP layer like every other route.
func (in *Interpreter) vmTranscript(sn *snapshot, c *Call, r Request) []byte {
	if sn.domainsByUUID[c.DomainUUID] == nil {
		return Render(Response(Hangup()))
	}
	if r.RecordingSid == "" {
		return Render(Response())
	}
	if r.TranscriptionStatus != "completed" {
		return Render(Response())
	}
	var found atomic.Bool // the store can repeat the edit later
	err := in.toggles.change(func(t *toggleState) {
		found.Store(false)
		for key, entry := range t.VoicemailIndex {
			if entry != nil && entry.SID == r.RecordingSid {
				found.Store(true)
				cp := *entry
				cp.Transcription = strings.TrimSpace(r.TranscriptionText)
				t.VoicemailIndex[key] = &cp
			}
		}
	})
	if err != nil {
		logf("vmtranscript: persist %s: %v", r.RecordingSid, err)
	}
	if !found.Load() {
		logf("vmtranscript: no index entry for recording %s; ignored", r.RecordingSid)
	}
	return Render(Response())
}
