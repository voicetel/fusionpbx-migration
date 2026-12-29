package runtime

import (
	"slices"
	"strings"

	"fusionpbx-migration/internal/model"
)

// The ivr application (switch_ivr_menu.c) with the menus FusionPBX's
// ivr.conf.lua gives it. FusionPBX's dialplans run it unless the setting
// ivr_menu/application is "lua". Unlike ivr_menu.lua:
//
//   - prompts without an answer and wrong entries are counted apart, and
//     max_timeouts or max_failures of them end the menu;
//   - an option's application that returns goes back to the menu, and a menu
//     that an option opened goes back to that one;
//   - direct dial takes as many digits as the settings say, and says so when
//     they are no user's;
//   - the exit sound is for the end of the menu, not for its options.
//
// The options a caller chose are put into the plan, with menuAgain after them.

// menuState is a menu the caller is in.
type menuState struct {
	UUID string `json:"uuid"`
	// Sub marks a menu opened by an option of the one before it.
	Sub bool `json:"sub,omitempty"`
	// Rest is how much of the plan was left when the menu began.
	Rest     int `json:"rest,omitempty"`
	Prompts  int `json:"prompts,omitempty"`
	Timeouts int `json:"timeouts,omitempty"`
	Failures int `json:"failures,omitempty"`
}

const (
	// menuDepth is how many menus FreeSWITCH opens from each other.
	menuDepth = 12
	// menuAgain is the plan item that returns to the menu.
	menuAgain = "menu again"
)

// menuSteps are the plan items only a menu's options make.
var menuSteps map[string]func(e *exec, data string)

func init() {
	menuSteps = map[string]func(e *exec, data string){
		menuAgain:   func(e *exec, _ string) { e.menuPrompt() },
		"menu-sub":  (*exec).menuSub,
		"menu-back": func(e *exec, _ string) { e.menuEnd() },
		"menu-top":  func(e *exec, _ string) { e.menuTop() },
		"menu-exit": func(e *exec, _ string) { e.menuExit() },
	}
}

func (e *exec) menu() *menuState { return &e.sess.Menus[len(e.sess.Menus)-1] }

// openMenu begins a menu, with its PIN if it has one.
func (e *exec) openMenu(menu *model.IVRMenu, sub bool) {
	e.sess.Menus = append(e.sess.Menus, menuState{UUID: menu.UUID, Sub: sub, Rest: len(e.sess.Plan) - e.sess.Cursor})
	if menu.PIN != "" {
		e.sess.Pending = &pending{Kind: "ivrpin", Ref: menu.UUID}
		e.ivrPIN(menu)
		return
	}
	e.menuPrompt()
}

// menuPrompt plays the greeting and takes digits, or ends the menu after too
// many failures.
func (e *exec) menuPrompt() {
	st := e.menu()
	menu := e.sn.findIVRMenu(e.call.DomainUUID, st.UUID)
	if menu == nil {
		e.note("ivr menu %q is gone", st.UUID)
		e.menuExit()
		return
	}
	failures := positiveOr(menu.MaxRetries, 3)
	timeouts := positiveOr(menu.MaxTimeouts, 3)
	if strings.TrimSpace(menu.MaxTimeouts) == "" {
		timeouts = failures
	}
	if st.Failures >= failures || st.Timeouts >= timeouts {
		e.note("ivr %q: ended after %d wrong entries and %d prompts without one", menu.Name, st.Failures, st.Timeouts)
		e.menuEnd()
		return
	}
	digits := atoiOr(menu.DigitLen, 0)
	for _, o := range menu.Options {
		if !strings.HasPrefix(o.Digits, "/") {
			digits = max(digits, len(o.Digits))
		}
	}
	st.Prompts++
	e.sess.Pending = &pending{Kind: "ivr", Ref: menu.UUID, Native: true}
	e.askMenu(menu, st.Prompts > 1, max(digits, 1), positiveOr(menu.TimeoutMS, 10000), "#")
}

// menuDigits handles what the caller entered, "" for nothing.
func (e *exec) menuDigits(menu *model.IVRMenu, digits string) {
	e.sess.Pending = nil
	st := e.menu()
	items := e.menuItems(menu, digits)
	switch {
	case digits == "":
		st.Timeouts++
		e.menuPrompt()
	case len(items) == 0:
		if menu.InvalidSound != "" {
			e.playMedia(&e.verbs, menu.InvalidSound)
		}
		st.Failures++
		e.menuPrompt()
	default:
		st.Failures = 0
		e.sess.Plan = slices.Concat(items, []planItem{{App: menuAgain}}, e.sess.Plan[e.sess.Cursor:])
		e.sess.Cursor = 0
	}
	if !e.halted() {
		e.run()
	}
}

// optionVars are the variables ivr.conf.lua lets an option use. Every other $
// of the parameter is dropped before these are substituted, as xml.sanitize
// does, so users write them without.
var optionVars = strings.NewReplacer(
	"{group.1}", "$1",
	"{group.2}", "$2",
	"{group.3}", "$3",
	"{accountcode}", "${accountcode}",
	"{uuid}", "${uuid}",
	"{caller_id_name}", "${caller_id_name}",
	"{caller_id_number}", "${caller_id_number}")

// optionParam applies ivr.conf.lua's transformation to an option's param:
// xml.sanitize removes every $, after $1..$3 (the regex captures it restores
// as {group.N}) were set aside; then the four {name} placeholders gain their $.
// XML escaping is skipped because the XML parser decoded it back.
func optionParam(param string) string {
	var b strings.Builder
	for i := 0; i < len(param); i++ {
		if param[i] == '$' {
			if i+1 < len(param) && param[i+1] >= '1' && param[i+1] <= '3' {
				b.WriteString(param[i : i+2])
				i++
				continue
			}
			continue
		}
		b.WriteByte(param[i])
	}
	return optionVars.Replace(b.String())
}

// menuItems are the actions of every option the digits match.
func (e *exec) menuItems(menu *model.IVRMenu, digits string) []planItem {
	var items []planItem
	chosen := false // an option of exactly these digits is no direct dial
	for _, o := range menu.Options {
		data := ""
		var caps []string
		if strings.HasPrefix(o.Digits, "/") {
			re := compileRegex(o.Digits)
			if re == nil {
				continue
			}
			if caps = re.FindStringSubmatch(digits); caps == nil {
				continue
			}
		} else if o.Digits != digits {
			continue
		} else if o.Action != "" {
			chosen = true
		}
		// ivr.conf.lua transforms the param before FreeSWITCH substitutes
		// regex captures: only $1..$3 survive the sanitize, and {group.N}
		// becomes $N for that substitution.
		o.Param = optionParam(o.Param)
		if caps != nil {
			o.Param = substituteCaptures(o.Param, caps)
		}
		app := strings.ToLower(strings.TrimSpace(o.Action))
		if app != "menu-back" {
			app, data = resolveIVROption(o)
		}
		switch app {
		case "":
			e.note("ivr %q option %q: unsupported action %q", menu.Name, o.Digits, o.Action)
			continue
		case "phrase", "menu-play-sound":
			app, data = "playback", soundRef(app, data)
		}
		items = append(items, planItem{App: app, Data: data})
	}
	if len(items) > 0 || chosen || !strings.EqualFold(menu.DirectDial, "true") || !isDigitString(digits) ||
		len(digits) < atoiOr(e.setting("ivr_menu/direct_dial_digits_min/numeric"), 2) ||
		len(digits) > atoiOr(e.setting("ivr_menu/direct_dial_digits_max/numeric"), 11) {
		return items
	}
	if e.findExtension(e.call.DomainUUID, digits) == nil {
		return []planItem{{App: "playback", Data: "ivr/ivr-that_was_an_invalid_entry.wav"}}
	}
	return []planItem{{App: "playback", Data: "ivr/ivr-call_being_transferred.wav"}, {App: "transfer", Data: digits + " XML " + e.call.DomainName}}
}

func (e *exec) menuSub(key string) {
	switch menu := e.sn.findIVRMenu(e.call.DomainUUID, strings.TrimSpace(key)); {
	case menu == nil || len(e.sess.Menus) >= menuDepth:
		e.note("sub-menu %q cannot be opened; leaving the menu", key)
		e.menuExit()
	case menu.UUID != e.menu().UUID: // itself: menuAgain does it
		e.openMenu(menu, true)
	}
}

// leaveMenu forgets the last menu and what was left to do in it.
func (e *exec) leaveMenu() menuState {
	st := *e.menu()
	e.sess.Menus = e.sess.Menus[:len(e.sess.Menus)-1]
	e.sess.Cursor = len(e.sess.Plan) - st.Rest
	return st
}

// menuEnd goes back to the menu before this one, or to the dialplan.
func (e *exec) menuEnd() {
	if e.leaveMenuSounding().Sub {
		e.menu().Prompts = 0 // with the long greeting
	}
}

// menuTop goes back to the first menu.
func (e *exec) menuTop() {
	for e.menu().Sub {
		e.leaveMenu()
		e.menu().Prompts = 0
	}
}

// menuExit goes back to the dialplan.
func (e *exec) menuExit() {
	for e.leaveMenuSounding().Sub {
	}
}

// leaveMenuSounding is leaveMenu with the exit sound, which is the first
// menu's alone.
func (e *exec) leaveMenuSounding() menuState {
	st := e.leaveMenu()
	if menu := e.sn.findIVRMenu(e.call.DomainUUID, st.UUID); !st.Sub && menu != nil && menu.ExitSound != "" {
		e.playMedia(&e.verbs, menu.ExitSound)
	}
	return st
}

// positiveOr is s as a number, def when it is not above 0.
func positiveOr(s string, def int) int {
	if n := atoiOr(s, 0); n > 0 {
		return n
	}
	return def
}
