package runtime

import (
	"net/url"
	"slices"
	"strconv"
	"strings"

	"fusionpbx-migration/internal/model"
)

// conferencePINTries is app/conference_center/index.lua's prompt budget:
// one get_pin_number call plus three retries after a bad PIN.
const conferencePINTries = 4

// actConferenceCenter implements "lua app.lua conference_center". The
// center's dialplan sets destination_number=$1 (the center extension) and
// pin_number=$2 (digits dialed after it, if any); the script prompts for a
// PIN (2–20 digits, "#"), looks the room up by moderator/participant PIN and
// joins the caller with the room's options.
func (e *exec) actConferenceCenter() {
	dest, _ := e.vars.Get("destination_number")
	center := e.findCenter(dest)
	if center == nil {
		e.note("conference center for %q not found in migrated config; hanging up", dest)
		e.hangup()
		return
	}
	if !center.Enabled {
		e.note("conference center %q is disabled; hanging up", center.Name)
		e.hangup()
		return
	}
	e.sess.Pending = &pending{Kind: "confpin", Ref: center.UUID}
	if pin, _ := e.vars.Get("pin_number"); strings.TrimSpace(pin) != "" {
		e.sess.Pending.Tries = 1
		if e.joinRoom(center, strings.TrimSpace(pin)) {
			return
		}
	}
	e.conferencePINPrompt(center)
}

// findCenter resolves the center by extension (destination_number), then by
// an explicit conference_center_uuid variable.
func (e *exec) findCenter(dest string) *model.Conference {
	if c := e.sn.findConference(e.call.DomainUUID, dest); c != nil {
		return c
	}
	if id, ok := e.vars.Get("conference_center_uuid"); ok {
		return e.sn.findConference(e.call.DomainUUID, id)
	}
	return nil
}

func (e *exec) conferencePINPrompt(center *model.Conference) {
	p := e.sess.Pending
	p.Tries++
	action, seq := e.callbackURL(EndpointConfPIN, url.Values{"center": {center.UUID}})
	if action == "" {
		e.note("conference center %q: runtime base URL not configured; cannot collect the PIN", center.Name)
		e.hangup()
		return
	}
	g := Gather().NumDigits(20).Timeout(5).FinishOnKey("#").Input("dtmf").Action(action).Method("POST")
	if center.Greeting != "" {
		e.playMedia(&g.verb.Children, center.Greeting)
	} else {
		e.playMedia(&g.verb.Children, "phrase:conference_enter_pin")
	}
	e.add(g.Verb())
	e.add(Redirect(action)) // timeout → empty PIN
	p.Seq = seq
	e.block = true
}

// resumeConferencePIN handles the PIN <Gather> callback.
func (e *exec) resumeConferencePIN(centerUUID, seq, digits string) {
	p := e.sess.Pending
	if p != nil && p.Kind == "conference" && e.seqOK(seq) {
		e.resumeConference(digits)
		return
	}
	if p == nil || p.Kind != "confpin" || (centerUUID != "" && centerUUID != p.Ref) || !e.seqOK(seq) {
		e.note("conference PIN callback does not match the pending prompt; hanging up")
		e.hangup()
		return
	}
	center := e.sn.findConference(e.call.DomainUUID, p.Ref)
	if center == nil {
		e.note("conference center %q vanished from the config; hanging up", p.Ref)
		e.hangup()
		return
	}
	if e.joinRoom(center, strings.TrimSpace(digits)) {
		return
	}
	if p.Tries >= conferencePINTries {
		e.add(Say("That pin number is not valid.", "", ""))
		e.hangup()
		return
	}
	if p.Tries >= 2 {
		e.add(Say("That pin number is not valid.", "", "")) // conf-bad-pin.wav
	}
	e.conferencePINPrompt(center)
}

// domainRooms are the rooms a PIN can open: the center's, then those of the
// domain's other centers. The script looks a PIN up in the whole domain, and
// FusionPBX keeps PINs unique there. It then joins a room of another center
// without the room's options; here they apply.
func (e *exec) domainRooms(center *model.Conference) []model.ConferenceRoom {
	rooms := slices.Clone(center.Rooms)
	for i := range e.sn.cfg.Conferences {
		if c := &e.sn.cfg.Conferences[i]; c.DomainUUID == center.DomainUUID && c.UUID != center.UUID {
			rooms = append(rooms, c.Rooms...)
		}
	}
	return rooms
}

// joinRoom looks the PIN up and, on a match, joins the room. It reports
// whether the caller was placed.
func (e *exec) joinRoom(center *model.Conference, pin string) bool {
	if len(pin) < 2 {
		return false
	}
	now := e.call.Now.In(e.serverLocation()).Format("2006-01-02 15:04:05")
	for _, r := range e.domainRooms(center) {
		if !r.Enabled || (pin != r.ModeratorPIN && pin != r.ParticipantPIN) {
			continue
		}
		// The script compares the schedule columns as strings against
		// os.date("%Y-%m-%d %X"), the server's clock.
		if r.StartDateTime != "" && r.StartDateTime > now {
			continue
		}
		if r.StopDateTime != "" && r.StopDateTime <= now {
			continue
		}
		moderator := pin == r.ModeratorPIN
		var attrs []Attr
		switch {
		case moderator:
			attrs = append(attrs, Attr{"startConferenceOnEnter", "true"})
			if r.ModeratorEnds {
				attrs = append(attrs, Attr{"endConferenceOnExit", "true"})
			}
		case r.WaitMod:
			attrs = append(attrs, Attr{"startConferenceOnEnter", "false"})
		}
		if r.Mute && !moderator {
			attrs = append(attrs, Attr{"muted", "true"})
		}
		if n := atoiOr(r.MaxMembers, 0); n >= 2 {
			if n > 250 {
				n = 250
			}
			attrs = append(attrs, Attr{"maxParticipants", strconv.Itoa(n)})
		}
		if r.Record {
			attrs = append(attrs, Attr{"record", "record-from-start"})
			if r.AnnounceRecording {
				e.playMedia(&e.verbs, "phrase:ivr-recording_started")
			}
		}
		if r.Silent {
			attrs = append(attrs, Attr{"beep", "false"})
		}
		if r.Announce {
			e.note("conference room %q: name announcement has no <Conference> counterpart; skipped", r.Name)
		}
		id := r.MeetingUUID
		if id == "" {
			id = r.UUID
		}
		e.sess.Pending = nil
		e.startDial(&dialJob{Kind: "conference", Room: model.ScopedName(e.call.DomainName, id), RoomAttrs: attrs})
		return true
	}
	return false
}

// ---------------------------------------------------------------------------
// The conference application
// ---------------------------------------------------------------------------

// conferenceAppTries is mod_conference's pin-retries, which no stock profile
// changes.
const conferenceAppTries = 3

// conferenceData is what the conference application is called with:
// "name[@domain][@profile][+pin][+flags{a|b}]".
type conferenceData struct {
	Room  string
	PIN   string
	Flags []string
}

// parseConference reads the data in mod_conference's order: the flags, then
// the PIN after the first "+", then the profile.
func parseConference(data string) conferenceData {
	var c conferenceData
	name, flags, _ := strings.Cut(data, "+flags{")
	flags, _, _ = strings.Cut(flags, "}")
	for _, f := range separate(strings.ReplaceAll(flags, ",", "|"), '|', 25) {
		if f != "" {
			c.Flags = append(c.Flags, strings.ToLower(f))
		}
	}
	name, c.PIN, _ = strings.Cut(name, "+")
	name, _, _ = strings.Cut(name, "@")
	c.Room = strings.TrimSpace(name)
	return c
}

// actConference joins the caller to a room, after asking for its PIN if it
// has one. Room names carry the domain: those of VoiceML are account-wide.
func (e *exec) actConference(data string) {
	c := parseConference(data)
	if c.Room == "" {
		e.note("conference with empty room name")
		return
	}
	if moderator, _ := e.vars.Get("conference_moderator_pin"); c.PIN != "" || moderator != "" {
		e.sess.Pending = &pending{Kind: "conference", Ref: data}
		e.conferenceAppPrompt(max(len(c.PIN), len(moderator)))
		return
	}
	e.joinConference(c, false)
}

// conferenceAppPrompt asks for a PIN of up to so many digits.
func (e *exec) conferenceAppPrompt(digits int) {
	action, seq := e.callbackURL(EndpointConfPIN, nil)
	if action == "" {
		e.note("conference: runtime base URL not configured; cannot collect the PIN")
		e.hangup()
		return
	}
	g := Gather().NumDigits(digits).Timeout(10).FinishOnKey("#").Input("dtmf").Action(action).Method("POST")
	e.playMedia(&g.verb.Children, "phrase:conference_enter_pin")
	e.add(g.Verb())
	e.add(Redirect(action)) // timeout → empty PIN
	e.sess.Pending.Tries++
	e.sess.Pending.Seq = seq
	e.block = true
}

// resumeConference checks the PIN entered for the conference application.
// After the last wrong one the application returns to the dialplan.
func (e *exec) resumeConference(digits string) {
	p := e.sess.Pending
	c := parseConference(p.Ref)
	moderator, _ := e.vars.Get("conference_moderator_pin")
	digits = strings.TrimSpace(digits)
	if digits != "" && (digits == c.PIN || digits == moderator) {
		e.sess.Pending = nil
		e.joinConference(c, digits != c.PIN)
		return
	}
	e.add(Say("That pin number is not valid.", "", "")) // conf-bad-pin.wav
	if p.Tries < conferenceAppTries {
		e.conferenceAppPrompt(max(len(c.PIN), len(moderator)))
		return
	}
	e.note("conference %q: no valid PIN entered; the caller is not let in", c.Room)
	e.resume()
}

func (e *exec) joinConference(c conferenceData, moderator bool) {
	var muted, waits, ends bool
	for _, f := range c.Flags {
		switch f {
		case "mute":
			muted = true
		case "moderator":
			moderator = true
		case "wait-mod":
			waits = true
		case "endconf":
			ends = true
		default:
			// Several flags in one pair of quotes are one unknown flag to
			// FreeSWITCH as well.
			e.note("conference flag %q has no <Conference> counterpart; ignored", f)
		}
	}
	var attrs []Attr
	if moderator || waits {
		attrs = append(attrs, Attr{"startConferenceOnEnter", strconv.FormatBool(moderator)})
	}
	if ends {
		attrs = append(attrs, Attr{"endConferenceOnExit", "true"})
	}
	if muted {
		attrs = append(attrs, Attr{"muted", "true"})
	}
	e.startDial(&dialJob{
		Kind:      "conference",
		Room:      model.ScopedName(e.call.DomainName, c.Room),
		RoomAttrs: attrs,
	})
}

// ---------------------------------------------------------------------------
// pin_number.lua
// ---------------------------------------------------------------------------

// pinNumberTries is pin_number.lua's max_tries.
const pinNumberTries = 3

// actPINNumber implements pin_number.lua: the dialplan sets pin_number to
// "database" (check v_pin_numbers), "voicemail" (check a voicemail box
// password) or a comma list of PINs, then runs the script, which prompts for
// 2–20 digits and continues the dialplan on success or hangs up after the
// last failed attempt.
func (e *exec) actPINNumber() {
	mode, _ := e.vars.Get("pin_number")
	e.sess.Pending = &pending{Kind: "pinnumber", Ref: strings.TrimSpace(mode)}
	e.pinNumberTry()
}

// pinNumberTry starts one round of check_pin_number. In voicemail mode it
// asks for an extension first: the PIN is then that mailbox's password.
func (e *exec) pinNumberTry() {
	p := e.sess.Pending
	p.Tries++
	p.PINUser, p.Timeouts = "", 0
	if p.voicemailPIN() {
		e.pinNumberGather(6, "phrase:pin_number_enter_extension")
		return
	}
	e.pinNumberGather(20, "phrase:voicemail_enter_pass")
}

// voicemailPIN reports whether pin_number.lua checks a mailbox password.
func (p *pending) voicemailPIN() bool { return strings.EqualFold(p.Ref, "voicemail") }

func (e *exec) pinNumberGather(digits int, prompt string) {
	action, seq := e.callbackURL(EndpointPINNumber, nil)
	if action == "" {
		e.note("pin_number.lua: runtime base URL not configured; cannot collect the PIN")
		e.hangup()
		return
	}
	g := Gather().NumDigits(digits).Timeout(5).FinishOnKey("#").Input("dtmf").Action(action).Method("POST")
	e.playMedia(&g.verb.Children, prompt)
	e.add(g.Verb())
	e.add(Redirect(action))
	e.sess.Pending.Seq = seq
	e.block = true
}

// resumePINNumber handles the pin_number.lua <Gather> callback.
func (e *exec) resumePINNumber(seq, digits string) {
	p := e.sess.Pending
	if p == nil || p.Kind != "pinnumber" || !e.seqOK(seq) {
		e.note("PIN callback does not match the pending prompt; hanging up")
		e.hangup()
		return
	}
	digits = strings.TrimSpace(digits)
	if p.voicemailPIN() && p.PINUser == "" {
		if digits != "" {
			p.PINUser = digits
			e.pinNumberGather(20, "phrase:voicemail_enter_pass")
			return
		}
		// playAndGetDigits asks three times; no extension ends the call.
		if p.Timeouts++; p.Timeouts < pinNumberTries {
			e.pinNumberGather(6, "phrase:pin_number_enter_extension")
			return
		}
		e.playMedia(&e.verbs, "phrase:voicemail_fail_auth")
		e.hangup()
		return
	}
	if e.pinNumberOK(p, digits) {
		e.vars.Set("pin_number", digits)
		e.resume()
		return
	}
	e.playMedia(&e.verbs, "phrase:voicemail_fail_auth")
	if p.Tries < pinNumberTries {
		e.pinNumberTry()
		return
	}
	e.hangup()
}

// pinNumberOK checks the digits against what the dialplan asked for.
func (e *exec) pinNumberOK(p *pending, digits string) bool {
	if len(digits) < 2 {
		return false
	}
	switch {
	case p.voicemailPIN():
		box := e.findVoicemail(e.call.DomainUUID, p.PINUser)
		return box != nil && box.Enabled && box.Extension == p.PINUser && box.Password == digits
	case strings.EqualFold(p.Ref, "database"):
		for _, pn := range e.sn.cfg.PINNumbers {
			if pn.Enabled && pn.DomainUUID == e.call.DomainUUID && pn.PIN == digits {
				if pn.AccountCode != "" {
					e.vars.Set("sip_h_X-accountcode", pn.AccountCode)
					e.vars.Set("accountcode", pn.AccountCode)
				}
				return true
			}
		}
		return false
	}
	return pinMatches(p.Ref, digits)
}
