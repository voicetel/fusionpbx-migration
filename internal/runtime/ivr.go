package runtime

import (
	"net/url"
	"slices"
	"strings"

	"fusionpbx-migration/internal/model"
)

// IVR menus as ivr_menu.lua runs them at the 4.4.0-baseline; those of the
// ivr application are in ivr_native.go. The script:
//
//	menu():  tries++ (give up once tries reach max_failures);
//	         first pass plays greet_long once, later passes greet_short with
//	         max_timeouts attempts; playAndGetDigits(1, digit_len, …,
//	         timeout, confirm_key).
//	options: every row whose digits match ("^d$" for numeric digits, else
//	         the row is a regex) is collected; menu-exec-app runs "<app>
//	         <data>" with $1 from the regex; phrase/streamfile return to the
//	         menu, any other action ends the menu (exit sound first).
//	direct dial: 1–5 digits naming a local user transfer to it.
//	invalid: invalid sound, menu() again.
//	give up: the script returns and the dialplan continues — FusionPBX puts
//	         the menu's exit action right after it.
//
// TwiML: each attempt is a <Gather> whose action posts the digits back, plus
// a <Redirect> to the same route that fires when the Gather times out.

// actIVR starts a menu for the "ivr <uuid>" application (ivr_native.go).
func (e *exec) actIVR(key string) {
	if menu := e.sn.findIVRMenu(e.call.DomainUUID, strings.TrimSpace(key)); menu != nil {
		e.openMenu(menu, false)
		return
	}
	e.note("ivr %q not found in migrated config", key)
}

// startIVR starts a menu for ivr_menu.lua, which does not ask for the PIN.
func (e *exec) startIVR(key string) {
	menu := e.sn.findIVRMenu(e.call.DomainUUID, strings.TrimSpace(key))
	if menu == nil {
		e.note("ivr %q not found in migrated config", key)
		return
	}
	// ivr_menu.lua: both caller_id_name and effective_caller_id_name carry
	// the prefix.
	if name, _ := e.vars.Get("caller_id_name"); menu.CIDPrefix != "" && name != "" {
		name = menu.CIDPrefix + "#" + name
		e.vars.Set("caller_id_name", name)
		e.vars.Set("effective_caller_id_name", name)
	}
	e.sess.Pending = &pending{Kind: "ivr", Ref: menu.UUID}
	e.ivrMenu(menu)
}

// ivrPIN asks for the menu's PIN. The switch waits 3 s for the first digit
// and 10 s for each other; a <Gather> has one timeout for both.
func (e *exec) ivrPIN(menu *model.IVRMenu) {
	e.askDigits("ivr", len(menu.PIN), 5, "phrase:ivr-please_enter_pin_followed_by_pound")
}

// resumeIVRPIN handles the PIN. After three wrong ones the application ends
// and the dialplan goes on, as when the menu gives up.
func (e *exec) resumeIVRPIN(digits string) {
	p := e.sess.Pending
	menu := e.sn.findIVRMenu(e.call.DomainUUID, p.Ref)
	switch {
	case menu == nil:
		e.note("PIN for unknown menu %q; hanging up", p.Ref)
		e.hangup()
	case digits == menu.PIN:
		e.menuPrompt()
	default:
		e.add(Say("That pin number is not valid.", "", "")) // conf-bad-pin.wav
		if p.Tries < 3 {
			e.ivrPIN(menu)
			return
		}
		e.note("ivr %q: wrong PIN from %q; leaving it", menu.Name, e.call.CallerIDNumber)
		if e.leaveMenu().Sub {
			e.menuExit()
		}
		e.resume()
	}
}

// ivrMenu is ivr_menu.lua's menu(): start the next pass or give up.
func (e *exec) ivrMenu(menu *model.IVRMenu) {
	p := e.sess.Pending
	maxFailures := atoiOr(menu.MaxRetries, 3)
	if p.Tries > 0 && p.Tries >= maxFailures {
		e.note("ivr %q: giving up after %d tries; returning to the dialplan", menu.Name, p.Tries)
		e.resume()
		return
	}
	p.Tries++
	p.Timeouts = 0
	e.ivrPrompt(menu)
}

// ivrPrompt emits one Gather attempt for the current pass.
func (e *exec) ivrPrompt(menu *model.IVRMenu) {
	key := menu.ConfirmKey
	if key == "" {
		key = "#"
	}
	e.askMenu(menu, e.sess.Pending.Tries > 1, positiveOr(menu.DigitLen, 5), atoiOr(menu.TimeoutMS, 3000), key)
}

// askMenu plays a menu's greeting, the short one when there is one and it is
// wanted, and has the digits sent to resumeIVR.
func (e *exec) askMenu(menu *model.IVRMenu, short bool, digitLen, timeoutMS int, key string) {
	sound := menu.Greeting
	if short && strings.TrimSpace(menu.GreetShort) != "" {
		sound = menu.GreetShort
	}
	timeout := max((timeoutMS+999)/1000, 1)
	action, seq := e.callbackURL(EndpointIVR, url.Values{"menu": {menu.UUID}})
	g := Gather().NumDigits(digitLen).Timeout(timeout).FinishOnKey(key).Input("dtmf")
	if action != "" {
		g.Action(action).Method("POST")
		if finishOption(menu, key) {
			g.ActionOnEmptyResult()
		}
	}
	e.playMedia(&g.verb.Children, sound)
	e.add(g.Verb())
	if action == "" {
		e.note("ivr %q: runtime base URL not configured; digits cannot be collected", menu.Name)
		e.stop = true
		return
	}
	// A Gather that times out falls through to the next verb: post back
	// with no digits, which is the timeout path.
	e.add(Redirect(action))
	e.sess.Pending.Seq = seq
	e.block = true
}

// finishOption reports whether the menu has an option on a key that finishes
// the entry. FreeSWITCH takes a key pressed during the greeting as the entry,
// so such an option works there. A <Gather> ended by that key alone has no
// digits: its action is requested only with actionOnEmptyResult, and names the
// key in FinishedOnKey.
func finishOption(menu *model.IVRMenu, keys string) bool {
	return slices.ContainsFunc(menu.Options, func(o model.IVRMenuOption) bool {
		return len(o.Digits) == 1 && strings.Contains(keys, o.Digits)
	})
}

// resumeIVR handles the IVR <Gather> callback. Without digits it is a timeout,
// unless finishedOnKey is an option's key.
func (e *exec) resumeIVR(menuUUID, seq, digits, finishedOnKey string) {
	p := e.sess.Pending
	if p == nil || p.Kind != "ivr" {
		// No live menu on this call (state expired or a replayed callback):
		// with an explicit menu, start it fresh; otherwise nothing to do.
		if menuUUID == "" {
			e.note("ivr callback with no pending menu; hanging up")
			e.hangup()
			return
		}
		if menu := e.sn.findIVRMenu(e.call.DomainUUID, menuUUID); menu != nil && menu.PIN != "" {
			e.actIVR(menuUUID) // whether the PIN was given is lost too
			return
		}
		p = &pending{Kind: "ivr", Ref: menuUUID, Native: true}
		e.sess.Pending = p
		e.sess.Menus = []menuState{{UUID: menuUUID, Prompts: 1, Rest: len(e.sess.Plan) - e.sess.Cursor}}
	}
	if menuUUID == "" {
		menuUUID = p.Ref
	}
	if menuUUID != p.Ref || !e.seqOK(seq) {
		e.note("ivr callback for menu %q (seq %q) does not match the pending prompt; ignoring it", menuUUID, seq)
		e.hangup()
		return
	}
	menu := e.sn.findIVRMenu(e.call.DomainUUID, p.Ref)
	if menu == nil {
		e.note("ivr callback for unknown menu %q; hanging up", p.Ref)
		e.hangup()
		return
	}

	digits = strings.TrimSpace(digits)
	if digits == "" && finishOption(menu, finishedOnKey) {
		digits = finishedOnKey
	}
	if p.Native {
		e.menuDigits(menu, digits)
		return
	}
	if digits == "" {
		attempts := 1
		if p.Tries > 1 {
			attempts = atoiOr(menu.MaxTimeouts, 3)
		}
		p.Timeouts++
		if p.Timeouts < attempts {
			e.ivrPrompt(menu)
			return
		}
		e.ivrMenu(menu)
		return
	}
	e.ivrOptions(menu, digits)
}

// ivrMatch is one matched option with its resolved application.
type ivrMatch struct {
	app, data string
}

// optionCapture replaces $1 in the data of a matched menu or mailbox option, as
// ivr_menu.lua and record_message.lua do for an expression with a parenthesis.
// Without a capture group, as in (?:…), $1 becomes empty.
func optionCapture(data, expr string, m []string) string {
	if !strings.Contains(expr, "(") {
		return data
	}
	group := ""
	if len(m) > 1 {
		group = m[1]
	}
	return strings.ReplaceAll(data, "$1", group)
}

// ivrOptions is ivr_menu.lua's menu_options().
func (e *exec) ivrOptions(menu *model.IVRMenu, digits string) {
	var matches []ivrMatch
	for _, opt := range menu.Options {
		pattern := opt.Digits
		if isDigitString(pattern) {
			pattern = "^" + pattern + "$"
		}
		re := compileRegex(pattern)
		if re == nil {
			continue
		}
		m := re.FindStringSubmatch(digits)
		if m == nil {
			continue
		}
		// ivr_menu.lua carries out menu-exec-app and phrase option rows
		// only; every other menu-* row is an unknown action ("invalid
		// action in ivr") and counts as no match, so direct dial or the
		// invalid sound follows instead of ending or re-entering the menu.
		if action := strings.ToLower(strings.TrimSpace(opt.Action)); strings.HasPrefix(action, "menu-") && action != "menu-exec-app" {
			e.note("ivr %q option %q: ivr_menu.lua does not carry out action %q; skipped", menu.Name, opt.Digits, opt.Action)
			continue
		}
		app, data := resolveIVROption(opt)
		if app == "" {
			e.note("ivr %q option %q: unsupported action %q", menu.Name, opt.Digits, opt.Action)
			continue
		}
		matches = append(matches, ivrMatch{app: app, data: optionCapture(data, opt.Digits, m)})
	}

	if len(matches) > 0 {
		for _, mt := range matches {
			switch mt.app {
			case "phrase", "menu-play-sound":
				e.playMedia(&e.verbs, soundRef(mt.app, mt.data))
			case "menu-top":
				e.ivrMenu(menu)
				return
			case "menu-sub":
				e.sess.Pending = nil
				e.actIVR(mt.data)
				return
			case "lua":
				if file, ok := streamedFile(mt.data); ok {
					e.playMedia(&e.verbs, file) // ivr_menu.lua returns to the menu after streamfile.lua
					continue
				}
				fallthrough
			default:
				// Run the action without returning to the menu: the script
				// ends after it, so the dialplan continues unless the action
				// itself transfers, bridges or hangs up.
				if menu.ExitSound != "" {
					e.playMedia(&e.verbs, menu.ExitSound)
				}
				e.sess.Pending = nil
				e.runApp(mt.app, mt.data)
				if !e.halted() {
					e.run()
				}
				return
			}
		}
		e.ivrMenu(menu)
		return
	}

	// Direct dial: 1–5 digits naming a local user.
	if strings.EqualFold(menu.DirectDial, "true") && len(digits) < 6 {
		d := strings.NewReplacer("*", "", "#", "").Replace(digits)
		if x := e.findExtension(e.call.DomainUUID, d); x != nil {
			e.sess.Pending = nil
			ctx, _ := e.vars.Get("context")
			e.actTransfer(d + " XML " + ctx)
			return
		}
		// lua: run the menu again without the invalid sound.
		e.ivrMenu(menu)
		return
	}

	if menu.InvalidSound != "" {
		e.playMedia(&e.verbs, menu.InvalidSound)
	}
	e.ivrMenu(menu)
}

// resolveIVROption maps an option row to (application, data). ivr_menu.lua
// understands menu-exec-app ("<app> <data>") and phrase; the FreeSWITCH ivr
// app (mod_dptools) adds menu-sub/top/exit/play-sound. A legacy combined
// "app:data" action string is split.
func resolveIVROption(opt model.IVRMenuOption) (app, data string) {
	action := strings.ToLower(strings.TrimSpace(opt.Action))
	param := strings.TrimSpace(opt.Param)
	switch action {
	case "menu-exec-app":
		app, data, _ = strings.Cut(param, " ")
		return strings.ToLower(strings.TrimSpace(app)), strings.TrimSpace(data)
	case "phrase", "menu-play-sound", "menu-top", "menu-exit", "menu-sub":
		return action, param
	case "menu-back":
		return "menu-top", param
	}
	if verb, _, ok := strings.Cut(action, ":"); ok && param == "" {
		// Legacy rows stored "transfer:1000 XML ctx" in the action.
		_, rest, _ := strings.Cut(opt.Action, ":")
		return verb, strings.TrimSpace(rest)
	}
	switch action {
	case "transfer", "bridge", "voicemail", "hangup", "playback", "lua", "ivr", "conference", "callcenter", "set":
		return action, param
	case "menu":
		return "menu-sub", param
	}
	return "", ""
}

// soundRef turns an option's sound data into a playMedia reference.
func soundRef(app, data string) string {
	if app == "phrase" && !strings.HasPrefix(data, "phrase:") {
		return "phrase:" + data
	}
	return data
}
