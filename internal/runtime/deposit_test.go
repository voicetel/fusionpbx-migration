package runtime

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// vmDepositConfig: mailbox 1000 answers its own number, 1001 and 1002 exist.
func vmDepositConfig(change func(*model.Config)) *model.Config {
	cfg := &model.Config{
		Domains:   []model.Domain{{UUID: "d1", Name: "pbx.example.com", Settings: map[string]string{}}},
		Dialplans: vmDepositDialplan(),
		Voicemails: []model.Voicemail{vmBox(),
			{UUID: "v2", DomainUUID: "d1", Extension: "1001", Password: "5678", Enabled: true},
			{UUID: "v3", DomainUUID: "d1", Extension: "1002", Password: "9999", Enabled: true}},
	}
	if change != nil {
		change(cfg)
	}
	return cfg
}

// withVars sets channel variables before the mailbox takes the call.
func withVars(cfg *model.Config, vars ...string) {
	d := &cfg.Dialplans[1]
	last := d.Details[len(d.Details)-1]
	d.Details = d.Details[:len(d.Details)-1]
	for _, v := range vars {
		d.Details = append(d.Details, detail("0", "action", "set", v, ""))
	}
	d.Details = append(d.Details, last)
}

func TestVoicemailDepositPrompts(t *testing.T) {
	const person, instructions, recorded = "The person at extension 1 0 0 0 is", "Record your message", "<Play>https://media.example/mine.wav</Play>"
	greetings := func(cfg *model.Config) {
		cfg.VoicemailGreetings = []model.VoicemailGreeting{
			{UUID: "a", DomainUUID: "d1", GreetingID: "1", Mailbox: "1001", MigratedURL: "https://media.example/other.wav"},
			{UUID: "b", DomainUUID: "d1", GreetingID: "1", Mailbox: "1000", MigratedURL: "https://media.example/mine.wav"},
			{UUID: "c", DomainUUID: "d1", GreetingID: "2", Mailbox: "1000"},
		}
	}
	for name, tc := range map[string]struct {
		change    func(*model.Config)
		want, not []string
	}{
		"default":               {nil, []string{person, instructions, `maxLength="300" timeout="3"`}, []string{"<Play>"}},
		"greeting":              {func(c *model.Config) { greetings(c); c.Voicemails[0].GreetingID = "1" }, []string{recorded, instructions}, []string{person, "other.wav"}},
		"greeting by variable":  {func(c *model.Config) { greetings(c); withVars(c, "voicemail_greeting_number=1") }, []string{recorded}, []string{person}},
		"greeting not uploaded": {func(c *model.Config) { greetings(c); c.Voicemails[0].GreetingID = "2" }, []string{person}, []string{"<Play>"}},
		"greeting from an old document": {func(c *model.Config) {
			c.VoicemailGreetings = []model.VoicemailGreeting{{UUID: "1", DomainUUID: "d1", MigratedURL: "https://media.example/mine.wav"}}
			c.Voicemails[0].GreetingID = "1"
		}, []string{recorded}, []string{person}},
		"no greeting":          {func(c *model.Config) { c.Voicemails[0].GreetingID = "0" }, []string{instructions}, []string{person}},
		"skip_greeting":        {func(c *model.Config) { withVars(c, "skip_greeting=true") }, []string{instructions}, []string{person}},
		"alternate number":     {func(c *model.Config) { c.Voicemails[0].AltGreetingID = "+44" }, []string{"The person at extension 4 4 is"}, []string{person}},
		"no instructions":      {func(c *model.Config) { c.Voicemails[0].SkipInstructions = true }, []string{person}, []string{instructions}},
		"instructions forced":  {func(c *model.Config) { c.Voicemails[0].SkipInstructions = true; withVars(c, "skip_instructions=false") }, []string{instructions}, nil},
		"instructions skipped": {func(c *model.Config) { withVars(c, "skip_instructions=true") }, []string{person}, []string{instructions}},
		"limits": {func(c *model.Config) {
			c.Domains[0].Settings = map[string]string{"voicemail/message_max_length/numeric": "120", "voicemail/message_silence_seconds/numeric": "6",
				"global.voicemail/message_max_length/numeric": "60"}
		}, []string{`maxLength="120" timeout="6"`}, nil},
		"default limits of the install": {func(c *model.Config) {
			c.Domains[0].Settings = map[string]string{"global.voicemail/message_max_length/numeric": "60"}
		}, []string{`maxLength="60" timeout="3"`}, nil},
		"no silence detection": {func(c *model.Config) {
			c.Domains[0].Settings = map[string]string{"voicemail/message_silence_threshold/numeric": "0"}
		}, []string{`timeout="0"`}, nil},
		"nonsense limits": {func(c *model.Config) {
			c.Domains[0].Settings = map[string]string{"voicemail/message_max_length/numeric": "-1", "voicemail/message_silence_seconds/numeric": "x"}
		}, []string{`maxLength="300" timeout="3"`}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			got := body(vmInterp(t, vmDepositConfig(tc.change)).RunVoice(vmDepositCall(), ""))
			for _, w := range tc.want {
				if !strings.Contains(got, w) {
					t.Errorf("no %q in %s", w, got)
				}
			}
			for _, w := range tc.not {
				if strings.Contains(got, w) {
					t.Errorf("unwanted %q in %s", w, got)
				}
			}
		})
	}
}

func TestVoicemailDepositKeys(t *testing.T) {
	const record = "<Record "
	option := func(digits, action, param string) func(*model.Config) {
		return func(c *model.Config) {
			c.Voicemails[0].Options = append(c.Voicemails[0].Options, model.VoicemailOption{Digits: digits, Action: action, Param: param})
		}
	}
	transfer := "menu-exec-app"
	for name, tc := range map[string]struct {
		change func(*model.Config)
		digits string
		want   string
	}{
		"option":                {option("0", transfer, "transfer 1001 XML ${context}"), "0", "transfer_to=1001"},
		"option, other key":     {option("0", transfer, "transfer 1001 XML x"), "1", record},
		"option is exact":       {option("1", transfer, "transfer 1001 XML x"), "10", record},
		"option with a group":   {option(`^(10\d\d)$`, transfer, "transfer $1 XML x"), "1002", "transfer_to=1002"},
		"unsupported option":    {option("0", "menu-top", ""), "0", record},
		"invalid expression":    {option("(", transfer, "transfer 1001 XML x"), "0", record},
		"option without a verb": {option("0", transfer, "set a=b"), "0", record},
		"star":                  {nil, "*", "<Hangup/>"},
		"star with remote access": {func(c *model.Config) {
			c.Domains[0].Settings["voicemail/remote_access/boolean"] = "true"
		}, "*", "enter your pin"},
		"star and a number": {func(c *model.Config) {
			c.Domains[0].Settings["voicemail/remote_access/boolean"] = "true"
		}, "*97", "<Hangup/>"},
		"no key": {nil, "", record},
	} {
		t.Run(name, func(t *testing.T) {
			in := vmInterp(t, vmDepositConfig(tc.change))
			in.RunVoice(vmDepositCall(), "")
			got := body(in.RunVoicemailDigits(vmDepositCall(), tc.digits))
			if !strings.Contains(got, tc.want) {
				t.Fatalf("got %s, want %q", got, tc.want)
			}
			if tc.want == record && strings.Contains(got, "<Say>") {
				t.Errorf("the prompts are played again: %s", got)
			}
		})
	}
}

// deposit leaves a message and returns the document after the recording.
func deposit(in *Interpreter, sid string) string {
	in.RunVoice(vmDepositCall(), "")
	return recorded(in, sid)
}

func recorded(in *Interpreter, sid string) string {
	r := Request{Endpoint: EndpointDial, Call: vmDepositCall(), RecordingSid: sid}
	if sid != "" {
		r.RecordingURL = "https://api.example.com/Recordings/" + sid
	}
	return body(in.must(r))
}

func indexed(in *Interpreter) []string {
	return slices.Sorted(maps.Keys(in.toggles.VoicemailIndex))
}

func TestVoicemailAfterRecording(t *testing.T) {
	const menu = "To re-record, press 3."
	t.Run("menu", func(t *testing.T) {
		in := vmInterp(t, vmDepositConfig(nil))
		if got := deposit(in, "RE1"); !strings.Contains(got, menu) {
			t.Fatalf("no menu: %s", got)
		}
		if got := body(in.RunVoicemailDigits(vmDepositCall(), "1")); !strings.Contains(got, "<Play>https://api.example.com/Recordings/RE1</Play>") || !strings.Contains(got, menu) {
			t.Errorf("listen: %s", got)
		}
		if got := body(in.RunVoicemailDigits(vmDepositCall(), "3")); !strings.Contains(got, "<Record ") {
			t.Errorf("re-record: %s", got)
		}
		if got := indexed(in); len(got) != 0 {
			t.Errorf("the replaced message stays: %v", got)
		}
		recorded(in, "RE2")
		if got := body(in.RunVoicemailDigits(vmDepositCall(), "2")); !strings.Contains(got, "Message saved.") || !strings.Contains(got, "<Hangup/>") {
			t.Errorf("save: %s", got)
		}
		if got := indexed(in); !slices.Equal(got, []string{"RE2"}) {
			t.Errorf("filed: %v", got)
		}
	})
	t.Run("delete", func(t *testing.T) {
		in := vmInterp(t, vmDepositConfig(func(c *model.Config) { c.Voicemails[0].Copies = []string{"v2"} }))
		deposit(in, "RE1")
		if got := body(in.RunVoicemailDigits(vmDepositCall(), "7")); !strings.Contains(got, "Message deleted.") || len(indexed(in)) != 0 {
			t.Errorf("%s %v", got, indexed(in))
		}
	})
	t.Run("no answer keeps the message", func(t *testing.T) {
		in := vmInterp(t, vmDepositConfig(nil))
		deposit(in, "RE1")
		in.RunVoicemailDigits(vmDepositCall(), "")
		in.RunVoicemailDigits(vmDepositCall(), "")
		if got := body(in.RunVoicemailDigits(vmDepositCall(), "")); !strings.Contains(got, "Message saved.") || len(indexed(in)) != 1 {
			t.Errorf("%s %v", got, indexed(in))
		}
	})
	t.Run("silence is asked for three times", func(t *testing.T) {
		in := vmInterp(t, vmDepositConfig(nil))
		if got := deposit(in, ""); !strings.Contains(got, "try again") || !strings.Contains(got, "<Record ") {
			t.Fatalf("no second chance: %s", got)
		}
		recorded(in, "")
		if got := recorded(in, ""); strings.Contains(got, "<Record ") || !strings.Contains(got, "<Hangup/>") {
			t.Errorf("a fourth recording: %s", got)
		}
	})
	for name, change := range map[string]func(*model.Config){
		"mailbox without options":   func(c *model.Config) { c.Voicemails[0].SkipOptions = true },
		"skip_options":              func(c *model.Config) { withVars(c, "skip_options=true") },
		"skip_instructions is both": func(c *model.Config) { withVars(c, "skip_instructions=true") },
	} {
		t.Run(name, func(t *testing.T) {
			if got := deposit(vmInterp(t, vmDepositConfig(change)), "RE1"); strings.Contains(got, menu) || !strings.Contains(got, "<Hangup/>") {
				t.Errorf("got %s", got)
			}
		})
	}
	t.Run("session gone", func(t *testing.T) {
		in := vmInterp(t, vmDepositConfig(nil))
		in.RunVoice(vmDepositCall(), "")
		in.DropSession(vmDepositCall().CallSid)
		in.must(Request{Endpoint: EndpointDial, Call: vmDepositCall(), Query: map[string][]string{"seq": {"2"}, "voicemail": {"v1"}}, RecordingSid: "RE1"})
		if got := indexed(in); !slices.Equal(got, []string{"RE1"}) {
			t.Errorf("filed: %v", got)
		}
	})
}

func TestVoicemailCopies(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*model.Voicemail)
		want   []string
	}{
		"kept":                  {func(b *model.Voicemail) {}, []string{"RE1", "RE1@v2", "RE1@v3"}},
		"not kept":              {func(b *model.Voicemail) { b.DropAfterForward = true }, []string{"RE1@v2", "RE1@v3"}},
		"kept for its mail":     {func(b *model.Voicemail) { b.DropAfterForward, b.MailTo = true, "a@example.com" }, []string{"RE1", "RE1@v2", "RE1@v3"}},
		"no copies":             {func(b *model.Voicemail) { b.DropAfterForward, b.Copies = true, nil }, []string{"RE1"}},
		"unknown mailbox":       {func(b *model.Voicemail) { b.Copies = []string{"nope"} }, []string{"RE1"}},
		"not kept, one unknown": {func(b *model.Voicemail) { b.DropAfterForward, b.Copies = true, []string{"nope", "v2"} }, []string{"RE1@v2"}},
		"not kept, all unknown": {func(b *model.Voicemail) { b.DropAfterForward, b.Copies = true, []string{"nope"} }, []string{"RE1"}},
	} {
		t.Run(name, func(t *testing.T) {
			in := vmInterp(t, vmDepositConfig(func(c *model.Config) {
				c.Voicemails[0].Copies = []string{"v2", "v3"}
				tc.change(&c.Voicemails[0])
			}))
			deposit(in, "RE1")
			if got := indexed(in); !slices.Equal(got, tc.want) {
				t.Errorf("filed %v, want %v", got, tc.want)
			}
			// One transcription serves every copy.
			in.RunVMTranscript(vmDepositCall(), "RE1", "hello", "completed")
			for key, entry := range in.toggles.VoicemailIndex {
				if entry.Transcription != "hello" {
					t.Errorf("%s has no transcription", key)
				}
			}
		})
	}
}

func TestVoicemailAlternateDestination(t *testing.T) {
	config := func(vars ...string) *model.Config {
		return vmDepositConfig(func(c *model.Config) {
			c.Voicemails[0].AlternateDestination = "5000"
			withVars(c, append([]string{"voicemail_action=save", "voicemail_id=1000"}, vars...)...)
			last := &c.Dialplans[1].Details[len(c.Dialplans[1].Details)-1]
			last.Type, last.Data = "lua", "app.lua voicemail"
		})
	}
	if got := body(vmInterp(t, config()).RunVoice(vmDepositCall(), "")); !strings.Contains(got, "transfer_to=5000") {
		t.Errorf("not diverted: %s", got)
	}
	if got := body(vmInterp(t, config("dialed_extension=1000")).RunVoice(vmDepositCall(), "")); !strings.Contains(got, "<Record ") {
		t.Errorf("an extension's call was diverted: %s", got)
	}
}

func TestCallerIsToldThatThereIsNoMailbox(t *testing.T) {
	const text = "there is no voicemail box set up"
	config := func(global, own string, enabled bool) *model.Config {
		return vmDepositConfig(func(c *model.Config) {
			c.Voicemails[0].Enabled = enabled
			withVars(c, "voicemail_action=save", "voicemail_id=1000")
			details := c.Dialplans[1].Details
			last := details[len(details)-1]
			details[len(details)-1].Type, details[len(details)-1].Data = "lua", "app.lua voicemail"
			last.Type, last.Data, last.Order = "playback", "say:next", "999"
			c.Dialplans[1].Details = append(details, last)
			c.Domains[0].Settings = map[string]string{"global.voicemail/not_found_message/boolean": global, "voicemail/not_found_message/boolean": own}
		})
	}
	for name, tc := range map[string]struct {
		cfg        *model.Config
		told, goes bool
	}{
		"on":                {config("true", "", false), true, false},
		"off":               {config("false", "", false), false, true},
		"off in the domain": {config("true", "false", false), false, true},
		"has a mailbox":     {config("true", "", true), false, false},
	} {
		got := body(vmInterp(t, tc.cfg).RunVoice(vmDepositCall(), ""))
		if strings.Contains(got, text) != tc.told || strings.Contains(got, "next") != tc.goes || tc.told && !strings.Contains(got, "<Hangup") {
			t.Errorf("%s: %s", name, got)
		}
	}
}

// checkMail opens mailbox 1000 and starts on its new messages.
func checkMail(in *Interpreter) (press func(string) string, first string) {
	c := vmCallerCall("*97", "1000")
	in.RunVoice(c, "")
	press = func(d string) string { return body(in.RunVoicemailDigits(vmCallerCall("*97", "1000"), d)) }
	press("1234")
	return press, press("1")
}

func TestVoicemailMessageKeys(t *testing.T) {
	messages := func(c *model.Config) {
		c.Voicemails[0].Messages = []model.VoicemailMessage{
			{UUID: "m1", CallerNumber: "+12165550101", CreatedEpoch: "1733750000", MigratedURL: "https://media.example/m1.wav"},
			{UUID: "m2", CreatedEpoch: "1733760000"},
		}
	}
	const second = "New message number 2."
	for name, tc := range map[string]struct {
		keys   []string
		want   string
		status string // of the first message
	}{
		"replay":             {[]string{"1"}, "<Play>https://media.example/m1.wav</Play>", ""},
		"save":               {[]string{"2"}, second, "saved"},
		"envelope":           {[]string{"3"}, "From 1 2 1 6 5 5 5 0 1 0 1.", ""},
		"return the call":    {[]string{"5"}, "transfer_to=%2B12165550101", "saved"},
		"delete":             {[]string{"7"}, second, "deleted"},
		"no email":           {[]string{"9"}, "To save the recording", ""},
		"operator":           {[]string{"0"}, "transfer_to=0<", "saved"},
		"main menu":          {[]string{"*"}, "You have 2 new messages.", ""},
		"next":               {[]string{"#"}, second, ""},
		"another key":        {[]string{"4"}, second, "saved"},
		"one timeout":        {[]string{""}, "To save the recording", ""},
		"three timeouts":     {[]string{"", "", ""}, second, "saved"},
		"forward and keep":   {[]string{"8", "1001", "2"}, second, "saved"},
		"forward and delete": {[]string{"8", "1001", "1"}, second, "deleted"},
		"forward to nobody":  {[]string{"8", "7777"}, "That extension is not valid.", ""},
		"forward given up":   {[]string{"8", "", "", ""}, "To save the recording", ""},
		"last one":           {[]string{"#", "#"}, "You have 2 new messages.", ""},
		"no caller to call":  {[]string{"#", "5"}, "To save the recording", ""},
	} {
		t.Run(name, func(t *testing.T) {
			in := vmInterp(t, vmDepositConfig(messages))
			press, got := checkMail(in)
			if !strings.Contains(got, "New message number 1.") {
				t.Fatalf("first message: %s", got)
			}
			for _, k := range tc.keys {
				got = press(k)
			}
			if !strings.Contains(got, tc.want) {
				t.Errorf("got %s, want %q", got, tc.want)
			}
			if s := in.toggles.Voicemail["m1"]; s != tc.status {
				t.Errorf("status %q, want %q", s, tc.status)
			}
			if strings.HasPrefix(name, "forward and") {
				if e := in.toggles.VoicemailIndex["m1@v2"]; e == nil || e.URL != "https://media.example/m1.wav" || e.BoxUUID != "v2" || e.CallerNumber != "+12165550101" {
					t.Errorf("forwarded entry %+v", e)
				}
			}
		})
	}
}

// The introduction recorded when a message was forwarded plays before it, and
// goes along when it is forwarded again.
func TestVoicemailIntroduction(t *testing.T) {
	in := vmInterp(t, vmDepositConfig(func(c *model.Config) {
		c.Voicemails[0].Messages = []model.VoicemailMessage{{UUID: "m1", CreatedEpoch: "1733750000",
			IntroURL: "https://media.example/intro.wav", MigratedURL: "https://media.example/m1.wav"}}
	}))
	const both = "<Play>https://media.example/intro.wav</Play><Play>https://media.example/m1.wav</Play>"
	press, got := checkMail(in)
	if !strings.Contains(got, both) {
		t.Fatalf("got %s", got)
	}
	press("8")
	press("1001")
	c := vmCallerCall("*97", "1001")
	c.CallSid = "CA-1001"
	c.Caller.VoicemailUUID = "v2"
	in.RunVoice(c, "")
	in.RunVoicemailDigits(c, "5678")
	if got := body(in.RunVoicemailDigits(c, "1")); !strings.Contains(got, both) {
		t.Errorf("forwarded: %s", got)
	}
}

func TestVoicemailEnvelopeOrder(t *testing.T) {
	order := func(settings map[string]string) string {
		in := vmInterp(t, vmDepositConfig(func(c *model.Config) {
			c.Domains[0].Settings = settings
			c.Voicemails[0].Messages = []model.VoicemailMessage{{UUID: "m1", CallerNumber: "100", CreatedEpoch: "1733750000", MigratedURL: "u"}}
		}))
		_, got := checkMail(in)
		at := map[int]string{strings.Index(got, "From 1 0 0."): "caller", strings.Index(got, "Monday, December 9"): "date", strings.Index(got, "<Play>"): "audio"}
		var out []string
		for _, i := range slices.Sorted(maps.Keys(at)) {
			out = append(out, at[i])
		}
		return strings.Join(out, " ")
	}
	for want, settings := range map[string]map[string]string{
		"caller date audio": {},
		"date audio caller": {"voicemail/message_caller_id_number/text": "after"},
		"audio caller date": {"voicemail/message_caller_id_number/text": "last", "voicemail/message_date_time/text": "after"},
	} {
		if got := order(settings); got != want {
			t.Errorf("%v: %s, want %s", settings, got, want)
		}
	}
}

func TestVoicemailMenuEndsAfterThreeWrongAnswers(t *testing.T) {
	in := vmInterp(t, vmDepositConfig(nil))
	press, got := checkMail(in) // "1" with nothing new: the menu again
	if !strings.Contains(got, "You have 0 new messages.") {
		t.Fatalf("menu: %s", got)
	}
	press("9")
	press("")
	if got := press("9"); !strings.Contains(got, "Goodbye.") || !strings.Contains(got, "<Hangup/>") {
		t.Errorf("got %s", got)
	}
}

func TestVoicemailShortRecording(t *testing.T) {
	const again = "below the minimal acceptable length"
	record := func(in *Interpreter, sid, seconds, digits string) string {
		return body(in.must(Request{Endpoint: EndpointDial, Call: vmDepositCall(), RecordingSid: sid,
			RecordingURL: "https://api.example.com/Recordings/" + sid, RecordingDuration: seconds, Digits: digits}))
	}
	silence := func(seconds string) func(*model.Config) {
		return func(c *model.Config) {
			c.Domains[0].Settings["voicemail/message_silence_seconds/numeric"] = seconds
		}
	}
	for name, tc := range map[string]struct {
		change          func(*model.Config)
		seconds, digits string
		again, filed    bool
	}{
		"silence":                  {seconds: "3", digits: "timeout", again: true},
		"key at once":              {seconds: "1", digits: "#", again: true},
		"long enough":              {seconds: "4", digits: "#", filed: true},
		"no length":                {filed: true},
		"unreadable length":        {seconds: "x", filed: true},
		"hangup at the beep":       {seconds: "0", digits: "hangup"},
		"hangup after a second":    {seconds: "1", digits: "hangup"},
		"hangup, short message":    {seconds: "2", digits: "hangup", filed: true},
		"longer silence, at limit": {change: silence("5"), seconds: "5", digits: "timeout", again: true},
		"longer silence, over it":  {change: silence("5"), seconds: "6", digits: "timeout", filed: true},
	} {
		t.Run(name, func(t *testing.T) {
			in := vmInterp(t, vmDepositConfig(tc.change))
			in.RunVoice(vmDepositCall(), "")
			got := record(in, "RE1", tc.seconds, tc.digits)
			if strings.Contains(got, again) != tc.again || strings.Contains(got, "<Record ") != tc.again {
				t.Errorf("asked again: want %v: %s", tc.again, got)
			}
			if filed := len(indexed(in)) == 1; filed != tc.filed {
				t.Errorf("filed %v, want %v", filed, tc.filed)
			}
		})
	}
	for seconds, filed := range map[string]bool{"1": false, "3": true} {
		t.Run("third recording of "+seconds+" s", func(t *testing.T) {
			in := vmInterp(t, vmDepositConfig(nil))
			in.RunVoice(vmDepositCall(), "")
			record(in, "RE1", seconds, "timeout")
			record(in, "RE2", seconds, "timeout")
			got := record(in, "RE3", seconds, "timeout")
			if !strings.Contains(got, again) || strings.Contains(got, "<Record ") || strings.Contains(got, "To re-record, press 3.") != filed {
				t.Errorf("got %s", got)
			}
			if list := indexed(in); filed && !slices.Equal(list, []string{"RE3"}) || !filed && len(list) != 0 {
				t.Errorf("filed: %v", list)
			}
		})
	}
}
