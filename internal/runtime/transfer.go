package runtime

import (
	"net/url"
	"strings"
)

// A phone that was dialed transfers the caller with a SIP REFER. FreeSWITCH
// answers a blind one by transferring the caller's channel to the user part
// of the Refer-To (sofia_handle_sip_i_refer → switch_ivr_session_transfer):
// the dialplan runs for the CALLER, in the context the caller is in and with
// the variables it has. The transferring extension plays no part.
//
// VoiceML does the same with <Dial referUrl>. It requests the dial's action
// first, as for any call that ended, and discards that document; nothing in
// the request tells a transfer from a hang-up. Then it requests the referUrl
// and runs its document on the caller.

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
	return in.voice(sn, sess, c, dest, context)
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
		t = u
	}
	return strings.TrimSpace(t)
}
