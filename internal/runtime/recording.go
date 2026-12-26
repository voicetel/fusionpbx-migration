package runtime

import (
	"strings"

	"fusionpbx-migration/internal/model"
)

// FusionPBX records a call by attaching a recorder to the caller's channel:
// the user_record and record_all dialplans run ${uuid_record <uuid> start
// <path>}, a destination runs record_session, and the ring-group, follow-me
// and call-center code start it for a member who is to be recorded. It then
// runs until the call ends, through every transfer.
//
// The runtime remembers that the call is recorded and asks for a recording on
// each <Dial> and <Conference> that follows. Prompts, menus and voicemail
// around the dials are therefore not in it, and each dial makes its own
// recording. The path does not migrate: recordings go to the account's
// recording storage.

// uuidRecord answers the uuid_record API: "<uuid> start|stop <path> …".
// Muting (mask, pause) needs a live key press, which TwiML does not offer.
func (e *exec) uuidRecord(args string) (string, bool) {
	f := strings.Fields(args)
	if len(f) < 3 || f[0] != e.sess.CallSid {
		return "", false
	}
	switch strings.ToLower(f[1]) {
	case "start":
		e.sess.Recording = true
	case "stop":
		e.sess.Recording = false
	default:
		return "", false
	}
	return "+OK Success", true
}

// recordsUser reports whether the extension's user_record asks to record a
// call in this direction.
func (e *exec) recordsUser(x *model.Extension) bool {
	if x == nil {
		return false
	}
	want := directoryValue(x, "var", "user_record")
	direction, _ := e.vars.Get("call_direction")
	if direction == "" {
		direction = "local" // as the ring-group and follow-me scripts take it
	}
	return want == "all" || (want != "" && want == direction)
}

// dialRecording is the record value for a <Dial>. FreeSWITCH writes the two
// parties to a channel each when either stereo variable is set; VoiceML has
// the caller first in both cases, so the swap has no effect.
func (e *exec) dialRecording() string {
	for _, name := range []string{"record_stereo", "record_stereo_swap"} {
		if v, _ := e.vars.Get(name); isTrue(v) {
			return "record-from-answer-dual"
		}
	}
	return "record-from-answer"
}

// recordRoom adds the recording to a <Conference>, unless the room has its own.
func recordRoom(attrs []Attr) []Attr {
	for _, a := range attrs {
		if a.K == "record" {
			return attrs
		}
	}
	return append(attrs[:len(attrs):len(attrs)], Attr{"record", "record-from-start"})
}
