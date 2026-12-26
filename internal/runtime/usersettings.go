package runtime

import (
	"maps"
	"strings"

	"fusionpbx-migration/internal/model"
)

// doNotDisturb reports whether the user wants no calls: a bridge to them is
// busy, and ring groups and follow-me leave them out.
func doNotDisturb(x *model.Extension) bool {
	return isTrue(directoryValue(x, "var", "do_not_disturb"))
}

// findExtension is snapshot.findExtension with the settings made by phone.
func (e *exec) findExtension(domainUUID, key string) *model.Extension {
	return e.in.directoryEntry(e.sn.findExtension(domainUUID, key))
}

// directoryEntry lays the settings made by phone over a migrated extension,
// which stays as it is.
func (in *Interpreter) directoryEntry(x *model.Extension) *model.Extension {
	if x == nil {
		return nil
	}
	in.toggles.mu.Lock()
	set := in.toggles.Extensions[x.UUID]
	followMe, followMeSet := in.toggles.FollowMe[x.DomainUUID+"|"+x.Extension]
	in.toggles.mu.Unlock()
	if set == nil && !followMeSet {
		return x
	}
	out := *x
	out.Vars = maps.Clone(x.Vars)
	if out.Vars == nil {
		out.Vars = map[string]string{}
	}
	if followMeSet {
		out.Vars["follow_me_enabled"] = boolText(followMe)
	}
	maps.Copy(out.Vars, set) // the maps in toggles are replaced, never changed
	if v, ok := set["forward_all_enabled"]; ok {
		out.ForwardEnabled, out.ForwardDest = isTrue(v), set["forward_all_destination"]
	}
	return &out
}

func boolText(on bool) string {
	if on {
		return "true"
	}
	return "false"
}

// setExtensionVars stores directory variables set by phone.
func (in *Interpreter) setExtensionVars(x *model.Extension, vars map[string]string) error {
	in.toggles.mu.Lock()
	defer in.toggles.mu.Unlock()
	set := maps.Clone(in.toggles.Extensions[x.UUID])
	if set == nil {
		set = map[string]string{}
	}
	maps.Copy(set, vars)
	in.toggles.Extensions[x.UUID] = set
	return in.toggles.persistLocked()
}

// changeSettings stores what the caller set, and tells them. The scripts
// change the extension of the phone that calls; a caller who is no
// extension is refused, as is a change that cannot be stored.
func (e *exec) changeSettings(vars map[string]string, sounds ...*Verb) {
	if err := e.in.setExtensionVars(e.call.Caller, vars); err != nil {
		e.note("settings of extension %q could not be stored: %v", e.call.Caller.Extension, err)
		e.hangup()
		return
	}
	e.note("extension %q set %v by phone", e.call.Caller.Extension, vars)
	e.add(Pause(1))
	e.add(sounds...)
	e.hangup()
}

// callerSettings returns the calling extension and what "enabled" asks for,
// given the present state; nil when the call is to be refused.
func (e *exec) callerSettings(script string, on func(*model.Extension) bool) (x *model.Extension, enable bool) {
	if e.call.Caller == nil {
		e.note("%s: the caller is not an authenticated extension of this domain; refused", script)
		e.playMedia(&e.verbs, "phrase:voicemail_fail_auth")
		e.hangup()
		return nil, false
	}
	x = e.in.directoryEntry(e.call.Caller)
	enabled, _ := e.vars.Get("enabled")
	switch strings.TrimSpace(enabled) {
	case "true":
		return x, true
	case "false":
		return x, false
	case "toggle":
		return x, !on(x)
	}
	e.note("%s: enabled=%q is not true, false or toggle; nothing changed", script, enabled)
	e.hangup()
	return nil, false
}

// actDoNotDisturb is do_not_disturb.lua (*77 toggle, *78 on, *79 off). The
// busy-lamp fields, the phone's own indicator and the user's call-center
// status are not updated.
func (e *exec) actDoNotDisturb() {
	x, enable := e.callerSettings("do_not_disturb.lua", doNotDisturb)
	switch {
	case x == nil:
	case enable:
		e.changeSettings(map[string]string{"do_not_disturb": "true", "forward_all_enabled": "false", "forward_all_destination": x.ForwardDest},
			Say(phraseText["ivr-dnd_activated"], "", ""))
	default:
		e.changeSettings(map[string]string{"do_not_disturb": "false"}, Say(phraseText["ivr-dnd_cancelled"], "", ""))
	}
}

// callForwardTries is how often call_forward.lua asks for the destination.
const callForwardTries = 3

// actCallForward is call_forward.lua (*72 on, *73 off, *74 toggle). The
// destination is the script's argument, the forward_all_destination variable
// or asked for.
func (e *exec) actCallForward(data string) {
	if ask, _ := e.vars.Get("request_id"); isTrue(ask) {
		e.note("call_forward.lua: request_id=true (another extension's forwarding, with its voicemail PIN) is not supported")
		e.playMedia(&e.verbs, "phrase:voicemail_fail_auth")
		e.hangup()
		return
	}
	destination, _ := e.vars.Get("forward_all_destination")
	destination = strings.TrimSpace(destination)
	x, enable := e.callerSettings("call_forward.lua", func(x *model.Extension) bool {
		// Toggling with another destination changes it.
		return x.ForwardEnabled && (destination == "" || destination == x.ForwardDest)
	})
	if x == nil {
		return
	}
	if !enable {
		e.changeSettings(map[string]string{"forward_all_enabled": "false", "forward_all_destination": ""},
			Say(phraseText["ivr-call_forwarding_has_been_cancelled"], "", ""))
		return
	}
	if args := splitArgs(data); len(args) > 1 {
		destination = args[1]
	}
	if destination == "" {
		e.sess.Pending = &pending{Kind: "callforward"}
		e.callForwardPrompt()
		return
	}
	e.setCallForward(destination)
}

func (e *exec) setCallForward(destination string) {
	e.changeSettings(map[string]string{"forward_all_enabled": "true", "forward_all_destination": destination, "do_not_disturb": "false"},
		Say(spaced(destination), "", ""), Say(phraseText["ivr-call_forwarding_has_been_set"], "", ""))
}

func (e *exec) callForwardPrompt() {
	action, seq := e.callbackURL(EndpointRead, nil)
	if action == "" {
		e.note("call_forward.lua: runtime base URL not configured; cannot collect the destination")
		e.hangup()
		return
	}
	e.sess.Pending.Tries++
	e.sess.Pending.Seq = seq
	g := Gather().NumDigits(17).Timeout(5).FinishOnKey("#").Input("dtmf").Action(action).Method("POST")
	g.verb.Children = append(g.verb.Children, Say(phraseText["ivr-enter_destination_telephone_number"], "", ""))
	e.add(g.Verb())
	e.add(Redirect(action))
	e.block = true
}

func (e *exec) resumeCallForward(digits string) {
	switch {
	case e.call.Caller != nil && isDigitString(digits):
		e.setCallForward(digits)
	case e.sess.Pending.Tries < callForwardTries:
		e.callForwardPrompt()
	default:
		e.hangup()
	}
}
