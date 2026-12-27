package runtime

import (
	"fmt"
	"maps"
	"strconv"
	"strings"

	"fusionpbx-migration/internal/model"
)

// The advanced menu of *97: advanced.lua with record_greeting.lua,
// choose_greeting.lua and change_password.lua. Recording the owner's name
// (key 3) is not offered, because nothing plays that name.

// MailboxSettings are what a user changed by phone in the advanced menu. They
// win over the mailbox's migrated settings.
type MailboxSettings struct {
	Password string `json:"password,omitempty"`
	// GreetingID is the greeting in use, "" for the default one; nil when
	// it was not changed.
	GreetingID *string `json:"greeting_id,omitempty"`
	// Greetings has the greetings recorded by phone, number → URL of the
	// platform's recording.
	Greetings map[string]string `json:"greetings,omitempty"`
}

// findVoicemail is snapshot.findVoicemail with the settings made by phone.
func (e *exec) findVoicemail(domainUUID, key string) *model.Voicemail {
	box := e.sn.findVoicemail(domainUUID, key)
	if box == nil {
		return nil
	}
	set := e.in.mailboxSettings(box.UUID)
	if set.Password == "" && set.GreetingID == nil {
		return box
	}
	out := *box
	if set.Password != "" {
		out.Password = set.Password
	}
	if set.GreetingID != nil {
		out.GreetingID = *set.GreetingID
	}
	return &out
}

func (in *Interpreter) mailboxSettings(uuid string) MailboxSettings {
	in.toggles.mu.Lock()
	defer in.toggles.mu.Unlock()
	return in.toggles.Mailboxes[uuid]
}

// changeMailbox stores a change of the caller's mailbox.
func (e *exec) changeMailbox(box *model.Voicemail, what string, edit func(*MailboxSettings)) {
	err := e.in.toggles.change(func(t *toggleState) {
		set := t.Mailboxes[box.UUID]
		set.Greetings = maps.Clone(set.Greetings) // readers keep the old one
		edit(&set)
		t.Mailboxes[box.UUID] = set
	})
	if err != nil {
		e.note("voicemail %s: the new %s could not be persisted: %v", box.Extension, what, err)
	}
	e.note("voicemail %s: %s changed by phone", box.Extension, what)
}

// greetingURL is the audio of a mailbox's greeting, "" when there is none.
func (e *exec) greetingURL(box *model.Voicemail, number string) string {
	if u := e.in.mailboxSettings(box.UUID).Greetings[number]; u != "" {
		return u
	}
	if g := e.sn.findVoicemailGreeting(box, number); g != nil {
		return g.MigratedURL
	}
	return ""
}

// vmAdvanced plays the advanced menu.
func (e *exec) vmAdvanced(before ...*Verb) {
	p := e.sess.Pending
	p.VMStage, p.VMTries = "advanced", 0
	e.vmAsk(1, 5, "#", append(before,
		Say("To record a greeting, press 1.", "", ""),
		Say("To choose a greeting, press 2.", "", ""),
		Say("To change your pin number, press 6.", "", ""),
		Say("For the main menu, press 0.", "", "")))
}

// vmAdvancedStage handles the caller's answer in the advanced menu and in
// what it leads to. handled is false for the other stages.
func (e *exec) vmAdvancedStage(box *model.Voicemail, digits string, rec RecordResult) (handled bool) {
	switch e.sess.Pending.VMStage {
	case "advanced":
		e.vmAdvancedSelect(box, digits)
	case "greeting-choose":
		e.vmChooseGreeting(box, digits)
	case "greeting-number":
		e.vmGreetingNumber(box, digits)
	case "greeting-record":
		e.vmGreetingRecorded(rec)
	case "greeting-keep":
		e.vmGreetingMenu(box, digits)
	case "password":
		e.vmNewPassword(box, digits)
	default:
		return false
	}
	return true
}

func (e *exec) vmAdvancedSelect(box *model.Voicemail, digits string) {
	p := e.sess.Pending
	switch digits {
	case "1":
		p.VMStage, p.Timeouts = "greeting-number", 0
		e.vmAskGreeting()
	case "2":
		p.VMStage, p.Timeouts = "greeting-choose", 0
		e.vmAskGreeting()
	case "6":
		p.VMStage, p.Timeouts = "password", 0
		e.vmAskPassword()
	case "0":
		p.Timeouts = 0
		e.vmMenu(box)
	default:
		// advanced.lua: if (timeouts <= max_timeouts) then advanced() else goodbye
		// — three invalid keys are retried, the fourth hangs up.
		if p.Timeouts++; p.Timeouts > vmMaxTimeouts {
			e.vmGoodbye()
			return
		}
		e.vmAdvanced()
	}
}

func (e *exec) vmAskGreeting(before ...*Verb) {
	e.vmAsk(1, 5, "#", append(before, Say("Choose a greeting between 1 and 9.", "", "")))
}

// vmGreetingRetry asks for the number again, or goes back to the menu.
func (e *exec) vmGreetingRetry() {
	p := e.sess.Pending
	invalid := Say("Invalid greeting number.", "", "")
	if p.Timeouts++; p.Timeouts < vmMaxTimeouts {
		e.vmAskGreeting(invalid)
		return
	}
	p.Timeouts = 0
	e.vmAdvanced(invalid)
}

// vmChooseGreeting puts another greeting in use; 0 is the default one.
func (e *exec) vmChooseGreeting(box *model.Voicemail, digits string) {
	number, audio := digits, e.greetingURL(box, digits)
	switch {
	case digits == "0":
		number = ""
	case digits == "" || audio == "":
		e.vmGreetingRetry()
		return
	}
	e.changeMailbox(box, "greeting", func(set *MailboxSettings) { set.GreetingID = &number })
	var said []*Verb
	if audio != "" {
		said = append(said, Play(audio))
	}
	e.sess.Pending.Timeouts = 0
	e.vmAdvanced(append(said, Say("Greeting "+digits+" selected.", "", ""))...)
}

func (e *exec) vmGreetingNumber(box *model.Voicemail, digits string) {
	if len(digits) != 1 || digits < "1" || digits > "9" {
		e.vmGreetingRetry()
		return
	}
	e.sess.Pending.VMList = []string{digits, ""}
	e.vmRecordGreeting()
}

// vmRecordGreeting records the greeting VMList has the number of. The
// recording is the platform's; the state gets its URL when it is saved.
func (e *exec) vmRecordGreeting() {
	p := e.sess.Pending
	action, seq := e.callbackURL(EndpointVM, nil)
	silence := e.vmLimit("greeting_silence_seconds", 3)
	if atoiOr(e.setting("voicemail/greeting_silence_threshold/numeric"), 200) <= 0 {
		silence = 0 // no silence detection
	}
	e.add(Say("Record your greeting at the tone, press any key or stop talking to end the recording.", "", ""),
		Record(
			Attr{"maxLength", strconv.Itoa(e.vmLimit("greeting_max_length", 90))},
			Attr{"timeout", strconv.Itoa(silence)},
			Attr{"playBeep", "true"},
			Attr{"action", action},
			Attr{"method", "POST"}),
		Redirect(action)) // nothing recorded
	p.VMStage, p.Seq = "greeting-record", seq
	e.block = true
}

func (e *exec) vmGreetingRecorded(rec RecordResult) {
	p := e.sess.Pending
	if rec.HungUp {
		e.hangup()
		return
	}
	p.Timeouts = 0
	if p.VMList[1] = strings.TrimSpace(rec.URL); p.VMList[1] == "" {
		e.note("voicemail: no greeting was recorded")
		e.vmAdvanced()
		return
	}
	p.VMStage = "greeting-keep"
	e.vmRecordedMenu()
}

// vmGreetingMenu is record_menu.lua for a greeting: only 2 keeps it.
func (e *exec) vmGreetingMenu(box *model.Voicemail, digits string) {
	p := e.sess.Pending
	number, audio := p.VMList[0], p.VMList[1]
	switch digits {
	case "1":
		e.vmRecordedMenu(Play(audio))
	case "2":
		e.changeMailbox(box, "greeting", func(set *MailboxSettings) {
			if set.Greetings == nil {
				set.Greetings = map[string]string{}
			}
			set.Greetings[number], set.GreetingID = audio, &number
		})
		p.Timeouts = 0
		e.vmAdvanced(Say("Greeting saved.", "", ""))
	case "3":
		e.vmRecordGreeting()
	case "7":
		p.Timeouts = 0
		e.vmAdvanced(Say("Recording deleted.", "", ""))
	case "*":
		e.vmGoodbye()
	default:
		if p.Timeouts++; p.Timeouts < vmMaxTimeouts {
			e.vmRecordedMenu()
			return
		}
		p.Timeouts = 0
		e.vmAdvanced()
	}
}

func (e *exec) vmAskPassword(before ...*Verb) {
	e.vmGather(append(before, Say("Please enter your new pin number, followed by the pound key.", "", ""))...)
}

// vmNewPassword stores the new PIN. With password_complexity off FusionPBX's
// change_password.lua takes a PIN of one digit (playAndGetDigits(1, 20)).
func (e *exec) vmNewPassword(box *model.Voicemail, digits string) {
	p := e.sess.Pending
	if problem := e.vmPasswordProblem(digits); problem != "" {
		if p.Timeouts++; p.Timeouts < vmMaxTimeouts {
			e.vmAskPassword(Say(problem, "", ""))
			return
		}
		p.Timeouts = 0
		e.vmAdvanced(Say(problem, "", ""), Say("Your pin number was not changed.", "", ""))
		return
	}
	e.changeMailbox(box, "PIN", func(set *MailboxSettings) { set.Password = digits })
	p.Timeouts = 0
	e.vmAdvanced(Say("Your pin number has been changed to "+spell(digits)+".", "", ""))
}

// vmPasswordProblem says what is wrong with a new PIN, "" when it is good.
// voicemail/password_complexity checks a least length and runs of three equal
// or ascending digits, as change_password.lua's Lua loops test them (its
// sequential table loop stops at i = 8, so ascending only). With complexity
// off change_password.lua takes any 1..20 digits from playAndGetDigits; empty
// digits (a gather timeout) are still refused here so a timeout cannot wipe
// the PIN to "".
func (e *exec) vmPasswordProblem(digits string) string {
	least, complexity := 1, isTrue(e.setting("voicemail/password_complexity/boolean"))
	if complexity {
		least = max(least, atoiOr(e.setting("voicemail/password_min_length/numeric"), least))
	}
	if !isDigitString(digits) || len(digits) < least {
		return fmt.Sprintf("Your pin number must have at least %d digits.", least)
	}
	for i := 2; complexity && i < len(digits); i++ {
		a, b, c := digits[i-2], digits[i-1], digits[i]
		if a == b && b == c || b == a+1 && c == b+1 {
			return "Your pin number is not secure. It must not have three equal or consecutive digits."
		}
	}
	return ""
}
