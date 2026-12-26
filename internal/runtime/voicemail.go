package runtime

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"fusionpbx-migration/internal/model"
)

// enabledVoicemail finds a mailbox that takes calls.
func (e *exec) enabledVoicemail(id string) *model.Voicemail {
	if box := e.sn.findVoicemail(e.call.DomainUUID, id); box != nil && box.Enabled {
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
		if x := e.sn.findExtension(e.call.DomainUUID, id); x != nil && x.NumberAlias != "" {
			id = x.NumberAlias
		}
	}
	switch action = strings.ToLower(strings.TrimSpace(action)); {
	case action == "save":
		box := e.enabledVoicemail(id)
		if box == nil {
			// index.lua takes no message either; the dialplan goes on.
			e.note("voicemail: %q has no enabled mailbox; no message taken", id)
			return
		}
		e.voicemailDeposit(box)
	case action == "check" && id == "":
		e.voicemailLogin(nil, false)
	case action == "check":
		box := e.enabledVoicemail(id)
		if box == nil {
			e.note("voicemail: %q has no enabled mailbox", id)
			e.playMedia(&e.verbs, "phrase:voicemail_invalid_extension")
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

// resumeVoicemail handles the voicemail <Gather> callback for the current
// stage. An empty Digits is a timeout and re-prompts the same stage.
func (e *exec) resumeVoicemail(digits string) {
	p := e.sess.Pending
	if p == nil || p.Kind != "voicemail" {
		e.hangup()
		return
	}
	digits = strings.TrimSpace(digits)
	switch p.VMStage {
	case "id":
		e.vmResolveID(digits)
	case "pin":
		e.vmCheckPIN(digits)
	case "menu":
		e.vmMenuSelect(digits)
	case "message":
		e.vmMessageOption(digits)
	}
}

// vmGather emits a <Gather> whose callback re-enters the vm endpoint. The
// prompt verbs are the Gather's children.
func (e *exec) vmGather(prompts ...*Verb) {
	action, seq := e.callbackURL(EndpointVM, nil)
	g := Gather().NumDigits(20).Timeout(5).FinishOnKey("#").Input("dtmf")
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
		e.vmGather(Say("Please enter your extension number, followed by the pound key.", "", ""))
		return
	}
	box := e.sn.findVoicemail(e.call.DomainUUID, digits)
	if box == nil || !box.Enabled {
		e.playMedia(&e.verbs, "phrase:voicemail_invalid_extension")
		e.hangup()
		return
	}
	e.sess.Pending.Ref = box.UUID
	e.sess.Pending.VMStage = "pin"
	e.vmGather(Say("Please enter your pin number, followed by the pound key.", "", ""))
}

// vmCheckPIN verifies the mailbox PIN (voicemail_password, kept in the
// runtime document because this path checks it, like conference/call-flow
// PINs). Three wrong attempts hang up.
func (e *exec) vmCheckPIN(digits string) {
	p := e.sess.Pending
	box := e.sn.findVoicemail(e.call.DomainUUID, p.Ref)
	if box == nil {
		e.hangup()
		return
	}
	if digits != "" && box.Password == digits {
		p.VMStage = "menu"
		p.VMTries = 0
		e.vmMenu(box)
		return
	}
	p.VMTries++
	if p.VMTries >= 3 {
		e.playMedia(&e.verbs, "phrase:voicemail_fail_auth")
		e.hangup()
		return
	}
	e.vmGather(Say("Please enter your pin number, followed by the pound key.", "", ""))
}

// vmMenu announces the mailbox's message counts and the menu options.
func (e *exec) vmMenu(box *model.Voicemail) {
	p := e.sess.Pending
	p.VMStage = "menu"
	newMsgs := e.vmMessages(box, "")
	savedMsgs := e.vmMessages(box, "saved")

	var prompts []*Verb
	if n := len(newMsgs); n > 0 {
		prompts = append(prompts, Say(fmt.Sprintf("You have %d new messages.", n), "", ""))
	}
	if n := len(savedMsgs); n > 0 {
		prompts = append(prompts, Say(fmt.Sprintf("You have %d saved messages.", n), "", ""))
	}
	if len(prompts) == 0 {
		prompts = append(prompts, Say("You have no messages.", "", ""))
	}
	if len(newMsgs) > 0 {
		prompts = append(prompts, Say("To listen to your new messages, press 1.", "", ""))
	}
	if len(savedMsgs) > 0 {
		prompts = append(prompts, Say("To listen to your saved messages, press 2.", "", ""))
	}
	prompts = append(prompts, Say("To exit, press star.", "", ""))
	e.vmGather(prompts...)
}

// vmMenuSelect routes the main-menu digit.
func (e *exec) vmMenuSelect(digits string) {
	p := e.sess.Pending
	box := e.sn.findVoicemail(e.call.DomainUUID, p.Ref)
	if box == nil {
		e.hangup()
		return
	}
	switch digits {
	case "1":
		e.vmList(box, "")
	case "2":
		e.vmList(box, "saved")
	case "*":
		e.playMedia(&e.verbs, "phrase:goodbye")
		e.hangup()
	default:
		e.vmMenu(box)
	}
}

// vmMsg is one message in the *97 list: a migrated FusionPBX message or a
// post-migration recording filed into the mailbox's index. Key is the
// status-override key (message uuid, or the platform RecordingSid).
type vmMsg struct {
	Key           string
	Created       time.Time // zero when the source has no timestamp
	CallerNumber  string
	URL           string // playable media URL ("" when the audio is not reachable)
	Transcription string
}

// vmList loads the chosen kind (new/saved) into the pending state and plays
// the first message.
func (e *exec) vmList(box *model.Voicemail, kind string) {
	p := e.sess.Pending
	msgs := e.vmMessages(box, kind)
	if len(msgs) == 0 {
		e.vmMenu(box)
		return
	}
	p.VMList = make([]string, len(msgs))
	for i, m := range msgs {
		p.VMList[i] = m.Key
	}
	p.VMIndex = 0
	p.VMStage = "message"
	e.vmPlay(box)
}

// vmPlay plays the current message and offers its options.
func (e *exec) vmPlay(box *model.Voicemail) {
	p := e.sess.Pending
	m := e.vmView(box, p.VMList[p.VMIndex])
	if m == nil {
		e.vmAdvance(box)
		return
	}

	// Intro: date/time then the caller, as voicemail.lua's listen_to_recording
	// says created_epoch and caller_id_number before the audio.
	if !m.Created.IsZero() {
		e.add(Say("Message received "+m.Created.In(e.location()).Format("Monday January 2 at 3:04 PM")+".", "", ""))
	}
	if num := m.CallerNumber; num != "" {
		e.add(Say("from "+num+".", "", ""))
	}

	// The message audio: migrated messages play their media-store URL;
	// post-migration messages play the platform recording's media URL.
	// Platform answer (recorded 2026-12-26, callBroadcast master):
	// the audio cache fetches <Play> media with no credentials
	// (internal/audio/cache.go fetch/clientFor) while a Recording media URL
	// sits behind account auth (internal/httpapi authMiddleware), so live
	// playback of a new message depends on the platform authorizing its own
	// <Play> fetch of Recording URLs (filed in callBroadcast, linked from
	// fusionpbx-migration #12). Until then such a <Play> dead-medias the
	// call exactly as any unreachable <Play> URL does. Without a URL the
	// transcription is spoken, or the no-audio note.
	switch {
	case m.URL != "":
		e.add(Play(m.URL))
	case m.Transcription != "":
		e.add(Say("Transcription: "+m.Transcription, "", ""))
	default:
		e.add(Say("This message has no audio.", "", ""))
	}

	e.vmGather(
		Say("To listen to the message again, press 1.", "", ""),
		Say("To save this message, press 2.", "", ""),
		Say("To delete this message, press 3.", "", ""),
		Say("For the next message, press 7.", "", ""),
		Say("To exit, press star.", "", ""),
	)
}

// vmMessageOption handles the per-message digit.
func (e *exec) vmMessageOption(digits string) {
	p := e.sess.Pending
	box := e.sn.findVoicemail(e.call.DomainUUID, p.Ref)
	if box == nil {
		e.hangup()
		return
	}
	switch digits {
	case "1": // replay
		e.vmPlay(box)
	case "2": // save
		e.vmSetStatus(p.VMList[p.VMIndex], "saved")
		e.vmAdvance(box)
	case "3": // delete
		// Deleting hides the message from *97. The platform Recording is
		// left in place: destroying a customer recording is an owner
		// decision (default hide), and migrated messages' IR audio is not
		// the runtime's to delete either.
		e.vmSetStatus(p.VMList[p.VMIndex], "deleted")
		e.vmAdvance(box)
	case "7": // next
		e.vmAdvance(box)
	case "*": // exit
		e.playMedia(&e.verbs, "phrase:goodbye")
		e.hangup()
	default:
		e.vmPlay(box)
	}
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

// vmSetStatus persists a message's save/delete toggle to the state file.
func (e *exec) vmSetStatus(uuid, status string) {
	e.in.toggles.mu.Lock()
	defer e.in.toggles.mu.Unlock()
	e.in.toggles.Voicemail[uuid] = status
	if err := e.in.toggles.persistLocked(); err != nil {
		e.note("voicemail: persist message status: %v", err)
	}
}

// vmSnapshot returns a private copy of the persisted voicemail state: the
// status-override map and the message index are both copied under the lock
// (entries included), so the *97 flow reads a stable image while another
// call deposits a message, saves/deletes one, or files a transcription.
// Reading the shared maps after unlocking would be a data race — the Go
// runtime fatal for a concurrent map access is unrecoverable and takes
// every live call on the process down.
func (e *exec) vmSnapshot() (map[string]string, map[string]*VMIndexEntry) {
	e.in.toggles.mu.Lock()
	defer e.in.toggles.mu.Unlock()
	overrides := make(map[string]string, len(e.in.toggles.Voicemail))
	for k, v := range e.in.toggles.Voicemail {
		overrides[k] = v
	}
	index := make(map[string]*VMIndexEntry, len(e.in.toggles.VoicemailIndex))
	for k, entry := range e.in.toggles.VoicemailIndex {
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
// stable: migrated messages keep the IR's row order on equal timestamps and
// indexed ones sort by RecordingSid. The runtime's persisted status override
// wins for both sources: "deleted" hides, "saved" files under the saved
// list, absent leaves the IR's static status for migrated messages and "new"
// for indexed ones.
func (e *exec) vmMessages(box *model.Voicemail, kind string) []*vmMsg {
	overrides, index := e.vmSnapshot()

	status := func(key, static string) bool {
		s := strings.ToLower(strings.TrimSpace(static))
		if ov, ok := overrides[key]; ok {
			s = ov
		}
		if s == "deleted" {
			return false
		}
		if kind == "" {
			return s != "saved"
		}
		return s == "saved"
	}

	out := make([]*vmMsg, 0, len(box.Messages)+len(index))
	for i := range box.Messages {
		m := &box.Messages[i]
		if !status(m.UUID, m.Status) {
			continue
		}
		msg := &vmMsg{
			Key:           m.UUID,
			CallerNumber:  strings.TrimSpace(m.CallerNumber),
			URL:           strings.TrimSpace(m.MigratedURL),
			Transcription: strings.TrimSpace(m.Transcription),
		}
		if t, ok := vmEpochTime(m.CreatedEpoch); ok {
			msg.Created = t
		}
		out = append(out, msg)
	}

	for _, entry := range index {
		if entry == nil || entry.DomainUUID != box.DomainUUID || entry.BoxUUID != box.UUID {
			continue
		}
		if !status(entry.SID, "") {
			continue
		}
		out = append(out, &vmMsg{
			Key:           entry.SID,
			Created:       entry.Created,
			CallerNumber:  strings.TrimSpace(entry.CallerNumber),
			URL:           strings.TrimSpace(entry.URL),
			Transcription: entry.Transcription,
		})
	}

	// voicemail.lua: ORDER BY created_epoch <message_order>.
	desc := e.vmMessageOrderDesc(box)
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

// vmMessageOrderDesc resolves FusionPBX's voicemail/message_order setting
// for the mailbox's domain (domain setting, then the global default;
// "desc" = newest first, anything else = the ascending default).
func (e *exec) vmMessageOrderDesc(box *model.Voicemail) bool {
	order := ""
	if d := e.sn.domainsByUUID[box.DomainUUID]; d != nil {
		order = d.Settings["voicemail/message_order/text"]
	}
	if order == "" {
		order = e.sn.global["voicemail/message_order/text"]
	}
	return strings.EqualFold(strings.TrimSpace(order), "desc")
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

// vmFileNewMessage files a completed voicemail deposit into the mailbox's
// *97 index: the audio and its metadata live in the platform's Recording
// resource; the runtime keeps only this pointer. A deposit with no
// recording (the caller hung up on the beep or stayed silent) is not
// indexed.
func (e *exec) vmFileNewMessage(boxUUID string, rec RecordResult) {
	if rec.SID == "" {
		return
	}
	box := e.sn.findVoicemail(e.call.DomainUUID, boxUUID)
	if box == nil {
		e.note("voicemail deposit for missing mailbox %q; not indexed", boxUUID)
		return
	}
	e.in.toggles.mu.Lock()
	defer e.in.toggles.mu.Unlock()
	if e.in.toggles.VoicemailIndex == nil {
		e.in.toggles.VoicemailIndex = map[string]*VMIndexEntry{}
	}
	e.in.toggles.VoicemailIndex[rec.SID] = &VMIndexEntry{
		SID:           rec.SID,
		URL:           strings.TrimSpace(rec.URL),
		BoxUUID:       box.UUID,
		DomainUUID:    box.DomainUUID,
		CallerNumber:  strings.TrimSpace(e.call.CallerIDNumber),
		Created:       e.call.Now,
		Duration:      strings.TrimSpace(rec.Duration),
		Transcription: rec.Transcription,
	}
	if err := e.in.toggles.persistLocked(); err != nil {
		e.note("voicemail: persist new message: %v", err)
	}
	e.note("voicemail: filed new message %s into mailbox %s", rec.SID, box.Extension)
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
// the transcription text is filed into the mailbox index entry the deposit's
// action callback created (keyed by RecordingSid). The deposit call is
// typically already over, so no per-call session is touched; the request is
// signature-verified by the HTTP layer like every other route.
func (in *Interpreter) vmTranscript(sn *snapshot, c *Call, r Request) []byte {
	if sn.domainsByUUID[c.DomainUUID] == nil {
		return Render(Response(Hangup()))
	}
	if r.RecordingSid == "" {
		return Render(Response())
	}
	in.toggles.mu.Lock()
	defer in.toggles.mu.Unlock()
	entry := in.toggles.VoicemailIndex[r.RecordingSid]
	if entry == nil {
		logf("vmtranscript: no index entry for recording %s; ignored", r.RecordingSid)
		return Render(Response())
	}
	if r.TranscriptionStatus == "completed" {
		// Copy-on-write: replace the entry instead of mutating it in place,
		// so a *97 reader holding a snapshot never sees a half-updated
		// struct.
		cp := *entry
		cp.Transcription = strings.TrimSpace(r.TranscriptionText)
		in.toggles.VoicemailIndex[r.RecordingSid] = &cp
		if err := in.toggles.persistLocked(); err != nil {
			logf("vmtranscript: persist %s: %v", r.RecordingSid, err)
		}
	}
	return Render(Response())
}
