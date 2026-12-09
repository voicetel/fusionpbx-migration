package runtime

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"fusionpbx-migration/internal/model"
)

// actVoicemailRetrieval starts the *97 voicemail-checking flow (voicemail.lua
// check_password → main_menu → listen_to_recording) as a TwiML <Gather> state
// machine. There is no platform mailbox to diverge from — this is exactly the
// voicemail-checking app a Twilio customer writes, using <Say>/<Play>/<Gather>.
func (e *exec) actVoicemailRetrieval() {
	// An internal caller checks their own box (their extension); an external
	// caller must enter a mailbox id first.
	var box *model.Voicemail
	if e.call.Caller != nil {
		box = e.sn.findVoicemail(e.call.DomainUUID, e.call.Caller.Extension)
		if box == nil && e.call.Caller.VoicemailUUID != "" {
			box = e.sn.findVoicemail(e.call.DomainUUID, e.call.Caller.VoicemailUUID)
		}
	}
	if box != nil && !box.Enabled {
		box = nil
	}
	e.sess.Pending = &pending{Kind: "voicemail"}
	if box == nil {
		e.sess.Pending.VMStage = "id"
		e.vmGather(Say("Please enter your extension number, followed by the pound key.", "", ""))
		return
	}
	e.sess.Pending.Ref = box.UUID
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
		p.VMList[i] = m.UUID
	}
	p.VMIndex = 0
	p.VMStage = "message"
	e.vmPlay(box)
}

// vmPlay plays the current message and offers its options.
func (e *exec) vmPlay(box *model.Voicemail) {
	p := e.sess.Pending
	m := e.vmMessage(box, p.VMList[p.VMIndex])
	if m == nil {
		e.vmAdvance(box)
		return
	}

	// Intro: date/time then the caller, as voicemail.lua's listen_to_recording
	// says created_epoch and caller_id_number before the audio.
	if t, ok := vmEpochTime(m.CreatedEpoch); ok {
		e.add(Say("Message received "+t.In(e.location()).Format("Monday January 2 at 3:04 PM")+".", "", ""))
	}
	if num := strings.TrimSpace(m.CallerNumber); num != "" {
		e.add(Say("from "+num+".", "", ""))
	}

	// The message audio: the migrated recording URL when the media store has
	// it; otherwise its transcription, or a note. New (post-migration)
	// messages land in the platform's Recording resource, outside this
	// runtime's copy, so only migrated messages are listed here.
	switch {
	case m.MigratedURL != "":
		e.add(Play(m.MigratedURL))
	case strings.TrimSpace(m.Transcription) != "":
		e.add(Say("Transcription: "+strings.TrimSpace(m.Transcription), "", ""))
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

// vmMessages returns the mailbox's messages of the given kind ("" = new,
// "saved" = saved), skipping deleted ones. The runtime's persisted toggle
// overrides the IR's static message_status.
func (e *exec) vmMessages(box *model.Voicemail, kind string) []*model.VoicemailMessage {
	e.in.toggles.mu.Lock()
	overrides := e.in.toggles.Voicemail
	e.in.toggles.mu.Unlock()
	out := make([]*model.VoicemailMessage, 0, len(box.Messages))
	for i := range box.Messages {
		m := &box.Messages[i]
		status := strings.ToLower(strings.TrimSpace(m.Status))
		if ov, ok := overrides[m.UUID]; ok {
			status = ov
		}
		if status == "deleted" {
			continue
		}
		if kind == "" && status == "" {
			out = append(out, m)
		} else if kind == "saved" && status == "saved" {
			out = append(out, m)
		}
	}
	return out
}

// vmMessage returns a message by uuid, or nil.
func (e *exec) vmMessage(box *model.Voicemail, uuid string) *model.VoicemailMessage {
	for i := range box.Messages {
		if box.Messages[i].UUID == uuid {
			return &box.Messages[i]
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
