package runtime

import (
	"math"
	"net/url"
	"strconv"
	"strings"

	"fusionpbx-migration/internal/model"
)

// Leaving a message: index.lua's "save" action, with play_greeting.lua,
// record_message.lua and record_menu.lua.

// vmDivert sends the caller to the mailbox's alternate destination instead of
// taking a message. index.lua leaves calls alone that a queue, a ring group
// or an extension's own dialplan sent here.
func (e *exec) vmDivert(box *model.Voicemail) bool {
	if box.AlternateDestination == "" {
		return false
	}
	for _, name := range []string{"cc_side", "cc_queue", "dialed_extension", "ring_group_uuid", "fifo_role"} {
		if v, _ := e.vars.Get(name); v != "" {
			e.note("voicemail %s: alternate destination not used, %s is set", box.Extension, name)
			return false
		}
	}
	e.actTransfer(box.AlternateDestination + " XML " + e.call.Context)
	return true
}

// voicemailDeposit takes a message for box (nil: for no mailbox).
func (e *exec) voicemailDeposit(box *model.Voicemail) {
	if box == nil {
		e.add(Say(vmInstructions, "", ""))
		e.vmRecord(nil, 0)
		return
	}
	e.vmPromptAndRecord(box, 0, e.vmGreeting(box))
}

const vmInstructions = "Record your message at the tone, press any key or stop talking to end the recording."

// vmGreeting is play_greeting.lua. The recorded greeting plays when its audio
// has been uploaded; the default one says the mailbox's number, or its
// alternate greeting number.
func (e *exec) vmGreeting(box *model.Voicemail) []*Verb {
	if v, _ := e.vars.Get("skip_greeting"); v == "true" {
		return nil
	}
	number := box.GreetingID
	if v, _ := e.vars.Get("voicemail_greeting_number"); v != "" {
		number = v
	}
	switch number {
	case "0": // no greeting
		return nil
	case "", "default":
	default:
		if audio := e.greetingURL(box, number); audio != "" {
			return []*Verb{Play(audio)}
		}
		e.note("voicemail %s: greeting %s has no uploaded audio; default greeting", box.Extension, number)
	}
	id := box.Extension
	if box.AltGreetingID != "" {
		id = box.AltGreetingID
	}
	return []*Verb{Say("The person at extension "+spell(id)+" is not available.", "", "")}
}

// vmPromptAndRecord plays the prompts and the instructions and records. The
// caller's keys during the prompts are the mailbox's options; without any,
// the <Gather> falls through to the <Record>.
func (e *exec) vmPromptAndRecord(box *model.Voicemail, tries int, prompts []*Verb) {
	skip, set := e.vars.Get("skip_instructions")
	if set && skip != "true" || !set && !box.SkipInstructions {
		prompts = append(prompts, Say(vmInstructions, "", ""))
	}
	action, seq := e.callbackURL(EndpointVM, nil)
	if action != "" {
		g := Gather().NumDigits(8).Timeout(1).FinishOnKey("#").Input("dtmf").Action(action).Method("POST")
		e.add(g.Add(prompts...).Verb())
	} else {
		e.verbs = append(e.verbs, prompts...)
	}
	e.vmRecord(box, tries)
	if e.sess.Pending != nil {
		e.sess.Pending.KeySeq = seq
	}
}

// vmDepositDigits handles keys pressed before the tone: "*" is the way into
// the mailbox when voicemail/remote_access allows it, other digits run the
// mailbox's options, and the recording follows unless an option took the call.
func (e *exec) vmDepositDigits(p *pending, digits string) {
	box := e.findVoicemail(e.call.DomainUUID, p.RecordBox)
	if box == nil {
		e.hangup()
		return
	}
	if strings.HasPrefix(digits, "*") {
		if digits == "*" && isTrue(e.setting("voicemail/remote_access/boolean")) {
			e.voicemailLogin(box, false)
			return
		}
		e.hangup()
		return
	}
	tries := p.VMTries
	if digits != "" {
		e.sess.Pending = nil
		for _, o := range box.Options {
			app, data, ok := vmOption(o, digits)
			if !ok {
				continue
			}
			if e.runApp(app, data); e.halted() {
				return
			}
		}
	}
	e.vmRecord(box, tries)
}

// vmOption matches a mailbox option: a number exactly, anything else as a
// regular expression whose first group replaces $1. Only menu-exec-app
// options do something.
func vmOption(o model.VoicemailOption, digits string) (app, data string, ok bool) {
	expr := strings.TrimSpace(o.Digits)
	if _, err := strconv.Atoi(expr); err == nil {
		expr = "^" + expr + "$"
	}
	re := compileRegex(expr)
	app, data = vmOptionAction(o)
	if expr == "" || re == nil || app == "" {
		return "", "", false
	}
	m := re.FindStringSubmatch(digits)
	if m == nil {
		return "", "", false
	}
	if len(m) > 1 {
		data = strings.ReplaceAll(data, "$1", m[1])
	}
	return app, data, true
}

// vmOptionAction is the application a mailbox option runs, "" for none.
func vmOptionAction(o model.VoicemailOption) (app, data string) {
	if o.Action != "menu-exec-app" {
		return "", ""
	}
	app, data, _ = strings.Cut(strings.TrimSpace(o.Param), " ")
	return app, data
}

// vmRecord emits the <Record> for a voicemail with FusionPBX's limits, a
// beep, and transcription when the mailbox enables it. Its action callback
// files the recording; a transcription arrives separately on the
// transcribeCallback request.
func (e *exec) vmRecord(box *model.Voicemail, tries int) {
	attrs := []Attr{
		{"maxLength", strconv.Itoa(e.vmLimit("message_max_length", 300))},
		{"timeout", strconv.Itoa(e.vmSilence())},
		{"playBeep", "true"},
	}
	transcribe := box != nil && box.Transcription
	if transcribe {
		attrs = append(attrs, Attr{"transcribe", "true"})
	}
	e.note("voicemail: <Record> (recording stored by the platform)")
	q := url.Values{}
	if box != nil {
		// A caller who hangs up may end the session before this callback
		// arrives: the URL says where the message belongs.
		q.Set("voicemail", box.UUID)
	}
	action, seq := e.callbackURL(EndpointDial, q)
	if action == "" {
		e.add(Record(attrs...))
		return
	}
	attrs = append(attrs, Attr{"action", action}, Attr{"method", "POST"})
	if transcribe {
		// The transcription result is POSTed to its own runtime endpoint
		// (signature-verified like every other route) and filed into the
		// mailbox index by RecordingSid.
		tURL, _ := e.callbackURL(EndpointVMTrans, nil)
		attrs = append(attrs, Attr{"transcribeCallback", tURL})
	}
	e.add(Record(attrs...))
	e.sess.Pending = &pending{Kind: "resume", Seq: seq, VMTries: tries}
	if box != nil {
		e.sess.Pending.RecordBox = box.UUID
	}
	e.block = true
}

// vmLimit reads a numeric voicemail setting.
func (e *exec) vmLimit(name string, def int) int {
	if n := atoiOr(e.setting("voicemail/"+name+"/numeric"), def); n > 0 {
		return n
	}
	return def
}

// vmSilence is the <Record timeout>: message_silence_seconds, or 0 (never)
// when the threshold is 0, which turns FreeSWITCH's silence detection off.
// Any other threshold has no counterpart; the platform uses its own.
func (e *exec) vmSilence() int {
	if atoiOr(e.setting("voicemail/message_silence_threshold/numeric"), 200) <= 0 {
		return 0
	}
	return e.vmLimit("message_silence_seconds", 3)
}

// resumeDeposit handles the voicemail <Record>'s action callback. The message
// is filed at once, because the caller may hang up at any time; the menu that
// follows can take it back. A recording of not more than the silence that ends
// one (message_silence_seconds) is asked for again, three times; one of a second
// or less is never a message, so silence or a hangup at the beep leaves none.
func (e *exec) resumeDeposit(p *pending, rec RecordResult) {
	box := e.findVoicemail(e.call.DomainUUID, p.RecordBox)
	if box == nil {
		e.note("voicemail deposit for missing mailbox %q; not indexed", p.RecordBox)
		e.hangup()
		return
	}
	seconds := math.MaxInt // unknown: keep the message
	if rec.SID == "" {
		seconds = 0
	} else if n, err := strconv.Atoi(strings.TrimSpace(rec.Duration)); err == nil {
		seconds = n
	}
	message := seconds > 1
	if rec.HungUp && !message {
		e.note("the caller left no message (%d s recorded)", seconds)
		e.hangup()
		return
	}
	if !rec.HungUp && seconds <= e.vmLimit("message_silence_seconds", 3) {
		e.add(Say("Your recording is below the minimal acceptable length, please try again.", "", ""))
		if p.VMTries+1 < vmMaxTimeouts {
			e.vmPromptAndRecord(box, p.VMTries+1, nil)
			return
		}
		if !message {
			e.vmGoodbye()
			return
		}
	}
	e.vmFileNewMessage(box, rec)
	if e.vmSkipOptions(box) {
		e.vmKeep()
		return
	}
	e.sess.Pending = &pending{Kind: "voicemail", Ref: box.UUID, VMStage: "recorded", VMList: []string{rec.SID, strings.TrimSpace(rec.URL)}}
	e.vmRecordedMenu()
}

// vmSkipOptions reports whether the menu after a recording is off: the
// channel variables decide before the mailbox's setting.
func (e *exec) vmSkipOptions(box *model.Voicemail) bool {
	for _, name := range []string{"skip_options", "skip_instructions"} {
		if v, ok := e.vars.Get(name); ok {
			return v == "true"
		}
	}
	return box.SkipOptions
}

func (e *exec) vmKeep() {
	e.add(Say("Message saved.", "", ""))
	e.vmGoodbye()
}

// vmRecordedMenu is record_menu.lua for a message.
func (e *exec) vmRecordedMenu(before ...*Verb) {
	e.vmKey("#", append(before,
		Say("To listen to the recording, press 1.", "", ""),
		Say("To save the recording, press 2.", "", ""),
		Say("To re-record, press 3.", "", ""),
		Say("To delete the recording, press 7.", "", ""))...)
}

// vmRecorded handles the caller's choice for the message just recorded.
// VMList holds the recording's sid and URL.
func (e *exec) vmRecorded(box *model.Voicemail, digits string) {
	p := e.sess.Pending
	sid, url := p.VMList[0], p.VMList[1]
	switch digits {
	case "1":
		if url == "" {
			e.vmRecordedMenu()
			return
		}
		e.vmRecordedMenu(Play(url))
	case "2":
		e.vmKeep()
	case "3":
		e.vmUnfile(sid)
		e.vmPromptAndRecord(box, 0, nil)
	case "7":
		e.vmUnfile(sid)
		e.add(Say("Message deleted.", "", ""))
		e.vmGoodbye()
	case "*":
		e.vmGoodbye()
	default:
		if p.VMTries++; p.VMTries < vmMaxTimeouts {
			e.vmRecordedMenu()
			return
		}
		e.vmKeep()
	}
}

// vmFileNewMessage files a completed deposit into the mailbox's *97 index and
// into those of the mailboxes that get a copy: the audio and its metadata
// live in the platform's Recording resource; the runtime keeps only pointers.
// A mailbox that forwards without keeping, and has no email address, does not
// list its own once another one has it. A copy can name a mailbox that was
// deleted: FusionPBX kept such entries until May 2025.
func (e *exec) vmFileNewMessage(box *model.Voicemail, rec RecordResult) {
	caller := e.call.CallerIDNumber
	if v, _ := e.vars.Get("effective_caller_id_number"); v != "" {
		caller = v
	}
	entry := VMIndexEntry{
		SID: rec.SID, URL: strings.TrimSpace(rec.URL), DomainUUID: box.DomainUUID,
		CallerNumber: strings.TrimSpace(caller), Created: e.call.Now,
		Duration: strings.TrimSpace(rec.Duration), Transcription: rec.Transcription,
	}
	copied := false
	for _, id := range box.Copies {
		to := e.findVoicemail(box.DomainUUID, id)
		if to == nil {
			e.note("voicemail %s: copy to unknown mailbox %q skipped", box.Extension, id)
			continue
		}
		c := entry
		c.BoxUUID = to.UUID
		e.vmFile(rec.SID+"@"+to.UUID, &c)
		copied = true
	}
	if box.DropAfterForward && copied && len(box.MailTo) <= 2 {
		return
	}
	entry.BoxUUID = box.UUID
	e.vmFile(rec.SID, &entry)
}

// vmFile writes an index entry, as a new message.
func (e *exec) vmFile(key string, entry *VMIndexEntry) {
	now := e.in.Now()
	err := e.in.toggles.change(func(t *toggleState) {
		t.pruneDeletedIndex(now)
		t.VoicemailIndex[key] = entry
		delete(t.Voicemail, key)
	})
	if err != nil {
		e.note("voicemail: persist new message: %v", err)
	}
	e.in.messagesChanged()
	e.note("voicemail: filed message %s into mailbox %s", key, entry.BoxUUID)
}

// vmUnfile takes a message the caller deleted out of every mailbox. The
// platform recording stays, like any message deleted in *97.
func (e *exec) vmUnfile(sid string) {
	err := e.in.toggles.change(func(t *toggleState) {
		for key, entry := range t.VoicemailIndex {
			if entry != nil && entry.SID == sid {
				delete(t.VoicemailIndex, key)
				delete(t.Voicemail, key)
			}
		}
	})
	if err != nil {
		e.note("voicemail: persist removed message: %v", err)
	}
	e.in.messagesChanged()
}
