package runtime

import (
	"net/url"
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

// joinRoom looks the PIN up and, on a match, joins the room. It reports
// whether the caller was placed.
func (e *exec) joinRoom(center *model.Conference, pin string) bool {
	if len(pin) < 2 {
		return false
	}
	now := e.call.Now.In(e.location()).Format("2006-01-02 15:04:05")
	for i := range center.Rooms {
		r := &center.Rooms[i]
		if !r.Enabled || (pin != r.ModeratorPIN && pin != r.ParticipantPIN) {
			continue
		}
		// The script compares the schedule columns as strings against
		// os.date("%Y-%m-%d %X").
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
	if strings.EqualFold(strings.TrimSpace(mode), "voicemail") {
		e.note("pin_number.lua voicemail mode needs voicemail box passwords, which do not migrate to the runtime; refusing the call")
		e.playMedia(&e.verbs, "phrase:voicemail_fail_auth")
		e.hangup()
		return
	}
	e.sess.Pending = &pending{Kind: "pinnumber", Ref: mode}
	e.pinNumberPrompt()
}

func (e *exec) pinNumberPrompt() {
	p := e.sess.Pending
	p.Tries++
	action, seq := e.callbackURL(EndpointPINNumber, nil)
	if action == "" {
		e.note("pin_number.lua: runtime base URL not configured; cannot collect the PIN")
		e.hangup()
		return
	}
	g := Gather().NumDigits(20).Timeout(5).FinishOnKey("#").Input("dtmf").Action(action).Method("POST")
	e.playMedia(&g.verb.Children, "phrase:voicemail_enter_pass")
	e.add(g.Verb())
	e.add(Redirect(action))
	p.Seq = seq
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
	ok := false
	if strings.EqualFold(p.Ref, "database") {
		for _, pn := range e.sn.cfg.PINNumbers {
			if pn.Enabled && pn.DomainUUID == e.call.DomainUUID && pn.PIN != "" && pn.PIN == digits {
				ok = true
				if pn.AccountCode != "" {
					e.vars.Set("sip_h_X-accountcode", pn.AccountCode)
					e.vars.Set("accountcode", pn.AccountCode)
				}
				break
			}
		}
	} else {
		ok = len(digits) >= 2 && pinMatches(p.Ref, digits)
	}
	if ok {
		e.vars.Set("pin_number", digits)
		e.resume()
		return
	}
	if p.Tries < pinNumberTries {
		e.playMedia(&e.verbs, "phrase:voicemail_fail_auth")
		e.pinNumberPrompt()
		return
	}
	e.playMedia(&e.verbs, "phrase:voicemail_fail_auth")
	e.hangup()
}
