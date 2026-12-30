package runtime

import (
	"net/url"
	"strconv"
	"strings"
)

// A phone transfers the other party with a SIP REFER. FreeSWITCH answers a
// blind one by transferring that party's channel to the user part of the
// Refer-To (sofia_handle_sip_i_refer → switch_ivr_session_transfer): the
// dialplan runs for the party that is TRANSFERRED, in the context it is in and
// with the variables it has. The transferring extension plays no part.
//
// VoiceML does the same with <Dial referUrl>:
//
//   - The called phone transfers the caller. The dial's action is requested
//     first, as for any call that ended, and its document discarded; nothing in
//     the request tells a transfer from a hang-up. Then the referUrl is
//     requested and its document runs on the caller.
//   - The calling phone transfers the called party. The referUrl is requested
//     for the called party's leg, which has a CallSid of its own, and its
//     document runs there (see webhookCall). The caller goes on with the dial's
//     action, which has no DialCallDuration then.

// dialTransferred is the status resumeDial gets for such an action.
const dialTransferred = "transferred"

// callerTransferred reports whether a dial's action follows a transfer by the
// calling phone. Any other bridge that ended has a duration; a conference has
// none either, and resumeDial treats it as it does any conference.
func (r *Request) callerTransferred() bool {
	return r.DialCallStatus == "completed" && r.DialBridged == "true" && r.DialCallDuration == ""
}

// canRefer reports whether the current step rings a phone: a telephone number
// cannot send a REFER, and VoiceML refuses one from a conference.
func (j *dialJob) canRefer() bool {
	if j.Step >= len(j.Steps) {
		return false
	}
	for _, l := range j.Steps[j.Step].Legs {
		if l.Kind == "sip" {
			return true
		}
	}
	return false
}

// refer runs the dialplan for the target of a transfer.
func (in *Interpreter) refer(sn *snapshot, sess *Session, c *Call, target, context string) []byte {
	dest := referUser(target)
	if dest == "" {
		logf("%s: transfer without a target (%q); hanging up", c.CallSid, target)
		in.sessions.drop(c.CallSid)
		return Render(Response(Hangup()))
	}
	if sess.Vars == nil {
		sess.Vars = map[string]string{}
	}
	sess.Vars["hangup_after_bridge"] = "false" // switch_ivr_session_transfer
	if c.Called && c.Caller != nil {
		context = c.Context // user_outgoing_channel puts a user's leg in its own context
	}
	return in.voice(sn, sess, c, dest, context)
}

// sessionTransferAllowed accounts for one FreeSWITCH session transfer before
// its <Redirect> is emitted, porting the budget in switch_ivr_session_transfer
// (src/switch_ivr.c on v1.11.4): max_session_transfers when non-empty (zstr
// check: NULL or ""), else max_forwards; when unset forwardval starts at 70,
// otherwise forwardval = atoi(var) - 1, and at <= 0 the switch hangs up with
// EXCHANGE_ROUTING_ERROR. The remaining count is stored back in the chosen
// channel variable, so it survives re-entry webhooks, stores and restarts with
// the rest of the call's variables.
func (e *exec) sessionTransferAllowed() bool {
	name := "max_session_transfers"
	val, _ := e.vars.Get(name)
	if val == "" {
		name = "max_forwards"
		val, _ = e.vars.Get(name)
	}
	remaining := 70
	if val != "" {
		n, _ := strtolPrefix(val) // C atoi: leading whitespace, sign, integer prefix
		remaining = n - 1
	}
	if remaining <= 0 {
		return false
	}
	e.vars.Set(name, strconv.Itoa(remaining))
	return true
}

// referUser is the user part of a Refer-To: "<sip:*99200@pbx.example.com>" →
// "*99200". As in FreeSWITCH the host does not matter.
func referUser(target string) string {
	t := strings.TrimSpace(target)
	if i := strings.IndexByte(t, '<'); i >= 0 { // a display name may precede it
		t = t[i+1:]
	}
	t, _, _ = strings.Cut(t, ">")
	if scheme, rest, ok := strings.Cut(t, ":"); ok {
		switch strings.ToLower(scheme) {
		case "sip", "sips", "tel":
			t = rest
		}
	}
	if i := strings.IndexAny(t, "@;?"); i >= 0 {
		t = t[:i]
	}
	if u, err := url.PathUnescape(t); err == nil { // %2A99200, %23
		t, _, _ = strings.Cut(u, "\x00") // where a C string ends
	}
	return strings.TrimSpace(t)
}
