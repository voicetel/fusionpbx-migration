package runtime

import (
	"testing"

	"fusionpbx-migration/internal/model"
)

// Twilio's <Record> attribute set (https://www.twilio.com/docs/voice/twiml/record)
// and VoiceML's twiml.xsd. transcribeCallback is always requested via POST:
// there is no transcribeCallbackMethod on <Record>, and emitting one makes
// VoiceML log a 12200 schema warning Notification on the call (#278).
var twilioRecordAttrs = map[string]bool{
	"action": true, "method": true, "timeout": true, "finishOnKey": true,
	"maxLength": true, "playBeep": true, "trim": true,
	"recordingStatusCallback": true, "recordingStatusCallbackMethod": true, "recordingStatusCallbackEvent": true,
	"transcribe": true, "transcribeCallback": true, "recordingConfigurationId": true,
}

func TestVMRecordEmitsOnlyTwilioRecordAttributes(t *testing.T) {
	cfg := rcfg()
	in := rinterp(cfg)
	c := destCall("1000")
	c.DomainName = "pbx.example.com"
	c.Context = "pbx.example.com"
	sess := &Session{sessionState: sessionState{CallSid: c.CallSid, Vars: map[string]string{}}}

	for _, transcribe := range []bool{false, true} {
		box := &model.Voicemail{UUID: "vm1", DomainUUID: "d1", Extension: "1000", Enabled: true, Transcription: transcribe}
		e := in.newExec(in.snap(), sess, c, true)
		e.vmRecord(box, 0)

		var rec *Verb
		for _, v := range e.verbs {
			if v.Name == "Record" {
				rec = v
			}
		}
		if rec == nil {
			t.Fatalf("transcribe=%v: no <Record> emitted", transcribe)
		}
		got := map[string]string{}
		for _, a := range rec.Attrs {
			if !twilioRecordAttrs[a.K] {
				t.Errorf("transcribe=%v: <Record> carries non-Twilio attribute %q (VoiceML logs 12200 for it)", transcribe, a.K)
			}
			got[a.K] = a.V
		}
		if got["method"] != "POST" || got["action"] == "" {
			t.Errorf("transcribe=%v: action/method = %q/%q, want non-empty action and POST", transcribe, got["action"], got["method"])
		}
		if transcribe {
			if got["transcribe"] != "true" || got["transcribeCallback"] == "" {
				t.Errorf("transcribe=true: transcribe=%q transcribeCallback=%q, want true and non-empty URL", got["transcribe"], got["transcribeCallback"])
			}
		} else if got["transcribe"] != "" || got["transcribeCallback"] != "" {
			t.Errorf("transcribe=false: emitted transcribe=%q transcribeCallback=%q", got["transcribe"], got["transcribeCallback"])
		}
	}
}
