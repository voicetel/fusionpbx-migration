package runtime

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// ---------------------------------------------------------------------------
// Asking the called party before the caller is connected: confirm.lua and
// FreeSWITCH's group_confirm_key/group_confirm_file. The url of a <Dial>
// target is the document the called party gets first; the call is connected
// when it ends, unless it hung up.
// ---------------------------------------------------------------------------

const (
	screenConfirm = "phrase:screen_confirm:"
	// recordedVar + a file name is the variable with the URL of what the
	// record application recorded as that file.
	recordedVar = "recorded:"

	confirmTries = 3 // confirm.lua's max_tries

	pressOne = "To accept, press %s."
	askFirst = "To accept, press %s. To reject, press 2."
)

// confirmLua is the question confirm.lua asks.
func confirmLua() url.Values { return url.Values{"key": {"1"}} }

// confirmFor is the question the variables get asks for, nil for none.
func (e *exec) confirmFor(get func(string) string) url.Values {
	key, file := strings.TrimSpace(get("group_confirm_key")), strings.TrimSpace(get("group_confirm_file"))
	switch {
	case key == "":
		return nil
	case key == "exec":
		if strings.Contains(file, "confirm.lua") {
			return confirmLua()
		}
		e.note("group_confirm_file %q is not carried out; the called party is connected without being asked", file)
		return nil
	case len(key) > 1:
		e.note("group_confirm_key %q is more than one key; the called party is connected without being asked", key)
		return nil
	}
	q := url.Values{"key": {key}}
	if name, ok := strings.CutPrefix(file, screenConfirm); ok {
		recorded, _ := e.vars.Get(recordedVar + name)
		q.Set("from", recorded)
	} else if file != "" {
		q.Set("sound", file)
	}
	return q
}

// ask has the called party of each leg asked, unless it already is.
func ask(legs []leg, question url.Values) []leg {
	for i := range legs {
		if legs[i].Confirm == "" {
			legs[i].Confirm = question.Encode()
		}
	}
	return legs
}

// confirmURL is the address of a leg's question, "" for none.
func (e *exec) confirmURL(l leg) string {
	if l.Confirm == "" || e.in.baseURL() == "" {
		return ""
	}
	return fmt.Sprintf("%s/domain/%s/%s?%s", e.in.baseURL(), e.call.DomainUUID, EndpointConfirm, l.Confirm)
}

// confirm is the document for the called party. It needs no session: its
// CallSid is the called party's leg, and the question is in the URL.
//
// It asks three times, as confirm.lua does, the second and third time in
// short, and hangs up.
//
// Where the question offers 2 to reject, the callbacks name the caller's call,
// for the dial to end as rejected rather than unanswered.
func (in *Interpreter) confirm(sn *snapshot, c *Call, q url.Values, digits, parent string) []byte {
	key, caller := q.Get("key"), q.Get("caller")
	if q.Get("try") == "" && !q.Has("from") && q.Get("sound") == "" {
		caller = parent
	}
	action := func(try string) string {
		next := url.Values{"key": {key}, "try": {try}}
		if caller != "" {
			next.Set("caller", caller)
		}
		return fmt.Sprintf("%s/domain/%s/%s?%s", in.baseURL(), c.DomainUUID, EndpointConfirm, next.Encode())
	}
	gather := func(try string, prompt ...*Verb) *Verb {
		return Gather().NumDigits(1).Timeout(5).FinishOnKey("").Input("dtmf").Action(action(try)).Method("POST").Add(prompt...).Verb()
	}
	again := Say(fmt.Sprintf(pressOne, key), "", "")
	// from is the question number n with this prompt, and those after it.
	from := func(n int, prompt ...*Verb) []byte {
		doc := []*Verb{gather(strconv.Itoa(n), prompt...)}
		for n++; n <= confirmTries; n++ {
			doc = append(doc, gather(strconv.Itoa(n), again))
		}
		return Render(Response(append(doc, Hangup())...))
	}

	switch try := q.Get("try"); {
	case try != "" && digits == key:
		logf("%s: the called party accepts the call", c.CallSid)
		return Render(Response())
	case try != "" && digits != "" && digits != "2" && atoiOr(try, confirmTries) < confirmTries:
		return from(atoiOr(try, 0)+1, Say(phraseText["ivr-that_was_an_invalid_entry"], "", ""), again)
	case try != "":
		logf("%s: the called party does not accept the call", c.CallSid)
		if digits == "2" && caller != "" {
			in.rejected(caller)
		}
		return Render(Response(Hangup()))
	}

	var prompt []*Verb
	switch {
	case q.Has("from"):
		if name := q.Get("from"); name != "" {
			prompt = append(prompt, Say("You have a call from", "", ""), Play(name))
		}
		prompt = append(prompt, again, Say("To reject, hang up.", "", ""))
	case q.Get("sound") != "":
		var problem string
		if prompt, problem = resolveSound(sn.cfg, c.DomainUUID, q.Get("sound")); problem != "" {
			logf("%s: sound %q %s; skipped", c.CallSid, q.Get("sound"), problem)
		}
		if len(prompt) == 0 {
			prompt = []*Verb{again}
		}
	default:
		prompt = append(prompt, Say(fmt.Sprintf(askFirst, key), "", ""))
	}
	return from(1, prompt...)
}

// rejected notes on the caller's call that the called party rejected it.
func (in *Interpreter) rejected(callSid string) {
	sess, err := in.sessions.acquire(callSid, in.Now())
	if err != nil {
		logf("%s: rejection not noted: %v", callSid, err)
		return
	}
	defer in.sessions.release(sess)
	if sess.Pending == nil || sess.Pending.Kind != "dial" {
		return // the caller is gone
	}
	sess.Pending.Rejected = true
	in.sessions.saveShared(sess)
}
