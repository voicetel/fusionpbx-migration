package runtime

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
)

// Verb is one TwiML element. Children nest inside it; Text is character data.
// Attributes are kept ordered so the rendered XML is deterministic (golden
// tests compare byte-for-byte).
type Verb struct {
	Name     string
	Attrs    []Attr
	Text     string
	Children []*Verb
}

// Attr is one ordered XML attribute.
type Attr struct{ K, V string }

// Response returns the TwiML root element.
func Response(children ...*Verb) *Verb {
	return &Verb{Name: "Response", Children: children}
}

// Say renders <Say voice=… language=…>text</Say>.
func Say(text string, voice, language string) *Verb {
	v := &Verb{Name: "Say", Text: text}
	if voice != "" {
		v.Attrs = append(v.Attrs, Attr{"voice", voice})
	}
	if language != "" {
		v.Attrs = append(v.Attrs, Attr{"language", language})
	}
	return v
}

// Play renders <Play>url</Play>.
func Play(url string) *Verb { return &Verb{Name: "Play", Text: url} }

// Pause renders <Pause length="n"/>.
func Pause(seconds int) *Verb {
	return &Verb{Name: "Pause", Attrs: []Attr{{"length", strconv.Itoa(seconds)}}}
}

// Hangup renders <Hangup/>.
func Hangup() *Verb { return &Verb{Name: "Hangup"} }

// Reject renders <Reject reason="…"/>.
func Reject(reason string) *Verb {
	if reason == "" {
		return &Verb{Name: "Reject"}
	}
	return &Verb{Name: "Reject", Attrs: []Attr{{"reason", reason}}}
}

// Redirect renders <Redirect>url</Redirect>.
func Redirect(url string) *Verb { return &Verb{Name: "Redirect", Text: url} }

// Record renders <Record …/>.
func Record(attrs ...Attr) *Verb {
	return &Verb{Name: "Record", Attrs: attrs}
}

// Gather renders <Gather …>children</Gather>.
type GatherBuilder struct {
	verb *Verb
}

// Gather starts a <Gather>. Chain With* then Finish.
func Gather() *GatherBuilder {
	return &GatherBuilder{verb: &Verb{Name: "Gather"}}
}

// NumDigits sets numDigits.
func (g *GatherBuilder) NumDigits(n int) *GatherBuilder {
	g.set("numDigits", strconv.Itoa(n))
	return g
}

// Timeout sets timeout (seconds).
func (g *GatherBuilder) Timeout(sec int) *GatherBuilder {
	g.set("timeout", strconv.Itoa(sec))
	return g
}

// FinishOnKey sets finishOnKey (# by default in Twilio; "" disables).
func (g *GatherBuilder) FinishOnKey(key string) *GatherBuilder {
	g.set("finishOnKey", key)
	return g
}

// Action sets the callback URL for the digits.
func (g *GatherBuilder) Action(url string) *GatherBuilder {
	g.set("action", url)
	return g
}

// Method sets the HTTP method for the action callback.
func (g *GatherBuilder) Method(m string) *GatherBuilder {
	g.set("method", m)
	return g
}

// ActionOnEmptyResult has the action requested without digits too.
func (g *GatherBuilder) ActionOnEmptyResult() *GatherBuilder {
	g.set("actionOnEmptyResult", "true")
	return g
}

// Input sets input types (dtmf, speech, dtmf speech).
func (g *GatherBuilder) Input(in string) *GatherBuilder {
	g.set("input", in)
	return g
}

func (g *GatherBuilder) set(k, v string) {
	for i := range g.verb.Attrs {
		if g.verb.Attrs[i].K == k {
			g.verb.Attrs[i].V = v
			return
		}
	}
	g.verb.Attrs = append(g.verb.Attrs, Attr{k, v})
}

// Add nests a verb inside the Gather.
func (g *GatherBuilder) Add(children ...*Verb) *GatherBuilder {
	g.verb.Children = append(g.verb.Children, children...)
	return g
}

// Verb returns the finished <Gather>.
func (g *GatherBuilder) Verb() *Verb { return g.verb }

// Dial renders <Dial …> with nested destination children.
type DialBuilder struct {
	verb *Verb
}

// Dial starts a <Dial>.
func Dial() *DialBuilder { return &DialBuilder{verb: &Verb{Name: "Dial"}} }

// Timeout sets the ring timeout (seconds).
func (d *DialBuilder) Timeout(sec int) *DialBuilder {
	d.set("timeout", strconv.Itoa(sec))
	return d
}

// CallerID sets the outbound caller id (owned ∪ verified enforced by the platform).
func (d *DialBuilder) CallerID(cid string) *DialBuilder {
	d.set("callerId", cid)
	return d
}

// CallerName sets the name that the called phones show.
func (d *DialBuilder) CallerName(name string) *DialBuilder {
	d.set("callerDisplayName", name)
	return d
}

// Record sets the recording mode.
func (d *DialBuilder) Record(mode string) *DialBuilder {
	d.set("record", mode)
	return d
}

// Action sets the post-Dial callback URL.
func (d *DialBuilder) Action(url string) *DialBuilder {
	d.set("action", url)
	return d
}

// Method sets the action callback method.
func (d *DialBuilder) Method(m string) *DialBuilder {
	d.set("method", m)
	return d
}

// AnswerOnBridge leaves the caller in ringing until a called party answers.
func (d *DialBuilder) AnswerOnBridge() *DialBuilder {
	d.set("answerOnBridge", "true")
	return d
}

// ReferURL sets the URL requested when a called phone transfers the caller.
func (d *DialBuilder) ReferURL(url string) *DialBuilder {
	d.set("referUrl", url)
	d.set("referMethod", "POST")
	return d
}

func (d *DialBuilder) set(k, v string) {
	if v == "" {
		return
	}
	for i := range d.verb.Attrs {
		if d.verb.Attrs[i].K == k {
			d.verb.Attrs[i].V = v
			return
		}
	}
	d.verb.Attrs = append(d.verb.Attrs, Attr{k, v})
}

// Number nests a <Number byoc="…" url="…">target</Number>.
func (d *DialBuilder) Number(target, byoc, url string) *DialBuilder {
	n := &Verb{Name: "Number", Text: target}
	if byoc != "" {
		n.Attrs = append(n.Attrs, Attr{"byoc", byoc})
	}
	if url != "" {
		n.Attrs = append(n.Attrs, Attr{"url", url})
	}
	d.verb.Children = append(d.verb.Children, n)
	return d
}

// Sip nests a <Sip url="…">target</Sip>.
func (d *DialBuilder) Sip(target, url string) *DialBuilder {
	s := &Verb{Name: "Sip", Text: target}
	if url != "" {
		s.Attrs = append(s.Attrs, Attr{"url", url})
	}
	d.verb.Children = append(d.verb.Children, s)
	return d
}

// Conference nests a <Conference …>room</Conference>.
func (d *DialBuilder) Conference(room string, attrs ...Attr) *DialBuilder {
	c := &Verb{Name: "Conference", Text: room, Attrs: attrs}
	d.verb.Children = append(d.verb.Children, c)
	return d
}

// Verb returns the finished <Dial>.
func (d *DialBuilder) Verb() *Verb { return d.verb }

// Render serializes a verb tree to TwiML XML with the standard declaration.
func Render(root *Verb) []byte {
	var buf bytes.Buffer
	buf.WriteString(`<?xml version="1.0" encoding="UTF-8"?>`)
	writeVerb(&buf, root, 0)
	return buf.Bytes()
}

func writeVerb(buf *bytes.Buffer, v *Verb, depth int) {
	if v == nil {
		return
	}
	buf.WriteByte('<')
	buf.WriteString(v.Name)
	for _, a := range v.Attrs {
		fmt.Fprintf(buf, ` %s="%s"`, a.K, escapeAttr(a.V))
	}
	hasBody := v.Text != "" || len(v.Children) > 0
	if !hasBody {
		buf.WriteString("/>")
		return
	}
	buf.WriteByte('>')
	if v.Text != "" {
		buf.WriteString(escapeText(v.Text))
	}
	for _, c := range v.Children {
		writeVerb(buf, c, depth+1)
	}
	fmt.Fprintf(buf, "</%s>", v.Name)
}

// xmlText leaves out the characters XML does not allow in any form (control
// characters, for the most part) and puts U+FFFD for bytes that are not UTF-8.
// One of them, in a caller's name for example, would spoil the document.
func xmlText(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r < ' ' && r != '\t' && r != '\n' && r != '\r', r == 0xFFFE, r == 0xFFFF:
			return -1
		}
		return r
	}, s)
}

func escapeText(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	return r.Replace(xmlText(s))
}

func escapeAttr(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")
	return r.Replace(xmlText(s))
}
