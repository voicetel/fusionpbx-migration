package model

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// blankField names a condition field that is always empty: what FreeSWITCH
// tests for field="".
const blankField = "${_blank}"

// ParseDialplanXML decodes the <extension> XML of v_dialplans.dialplan_xml
// into DialplanDetail rows. That column is what FreeSWITCH is served
// (dialplan.lua selects nothing else); v_dialplan_details is only the input
// of FusionPBX's form editor, and call flows and destinations have no such
// rows at all.
//
// Mapping rules (mirroring the FusionPBX dialplan editor's own XML→rows
// importer and mod_dialplan_xml's reading of the element):
//
//   - Each <condition> element becomes one condition group, numbered
//     sequentially from 0.
//
//   - A condition's field/expression pair becomes one condition row. A
//     condition without a field attribute always passes, whatever its
//     expression ("Absolute Condition"); field="" tests an empty string.
//
//   - Every FreeSWITCH datetime attribute on the element (wday, hour,
//     time-of-day, date-time, …) becomes its own condition row of that type.
//     All of them must match. Next to a field they are an alternative to it
//     (FieldOrTime): parse_exten lets a failed time be overruled by the field,
//     and a failed field does not take back a matching time.
//
//   - A <condition regex="all|any|xor"> carries its tests as <regex
//     field=… expression=…/> children; each child becomes a condition row
//     tagged with the group's Regex mode.
//
//   - <action>/<anti-action> children keep document order within their group
//     via order values incrementing by 10 (the editor's convention).
//
//   - An enabled="false" attribute has no effect: mod_dialplan_xml does not
//     read it. FusionPBX leaves disabled rows out when it writes the XML, so
//     it only occurs in XML typed by hand, where the switch runs the element.
//
//   - Attribute values (expression, break, data) are kept verbatim so the
//     runtime sees exactly what FreeSWITCH would have.
//
//   - What FreeSWITCH also reads and only hand-written XML has: the text of an
//     <expression> child replaces the expression attribute, the text of an
//     action its data, loop="n" adds an action n times, and a <condition>
//     within a <condition> follows it when that one passed. The rows cannot
//     hold a nested condition whose failure does not end the extension, which
//     is an error.
//
// The returned continue flag reflects the extension's continue attribute
// (keep evaluating further dialplans after a match).
func ParseDialplanXML(raw string) (details []DialplanDetail, continueFlag bool, err error) {
	dec := xml.NewDecoder(strings.NewReader(raw))
	p := &dialplanParser{test: -1}
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, false, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if err := p.start(t); err != nil {
				return nil, false, err
			}
		case xml.CharData:
			p.text.Write(t)
		case xml.EndElement:
			p.end(t.Name.Local)
		}
	}
	if p.groups == 0 {
		return nil, false, errNoCondition
	}
	return p.details, p.cont, nil
}

var errNoCondition = errors.New("no <condition> element found")

// parsedExtension is what ParseDialplanXML returns for an <extension>.
type parsedExtension struct {
	details []DialplanDetail
	goesOn  bool
}

// parseExtensions reads each <extension> of a dialplan_xml, of which FusionPBX
// allows several. FreeSWITCH hunts them one after the other. One without a
// condition never matches, so it is left out unless it is the only one.
func parseExtensions(raw string) ([]parsedExtension, error) {
	parts := splitExtensions(raw)
	var out []parsedExtension
	for _, part := range parts {
		details, goesOn, err := ParseDialplanXML(part)
		if err == errNoCondition && len(parts) > 1 {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, parsedExtension{details, goesOn})
	}
	if len(out) == 0 {
		return nil, errNoCondition
	}
	return out, nil
}

// splitExtensions cuts raw into its <extension> elements. What has fewer than
// two of them, or is not well-formed, comes back whole.
func splitExtensions(raw string) []string {
	dec := xml.NewDecoder(strings.NewReader(raw))
	var parts []string
	depth := 0 // within an <extension>
	var start int64
	for {
		before := dec.InputOffset()
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return []string{raw}
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local != "extension" {
				continue
			}
			if depth == 0 {
				start = before
			}
			depth++
		case xml.EndElement:
			if t.Name.Local != "extension" {
				continue
			}
			if depth--; depth == 0 {
				parts = append(parts, raw[start:dec.InputOffset()])
			}
		}
	}
	if len(parts) < 2 {
		return []string{raw}
	}
	return parts
}

// openCondition is a <condition> that is being read.
type openCondition struct {
	group, order int
	regexMode    string
	stops        bool // its failure ends the extension: break="on-false"
	fieldOrTime  bool // has a field and datetime attributes
}

type dialplanParser struct {
	details []DialplanDetail
	cont    bool
	groups  int
	open    []*openCondition
	// text is what was read of the innermost element so far, test the row
	// that an <expression> belongs to (-1: none), testDepth the element depth
	// of the <condition> or <regex> owning that row (an <expression> must be
	// its direct child, as switch_xml_child reads), depth the current element
	// nesting depth and loop how often the action being read is added.
	text      strings.Builder
	test      int
	testDepth int
	depth     int
	loop      int
}

// emit adds a row to the condition being read.
func (p *dialplanParser) emit(d DialplanDetail) {
	c := p.open[len(p.open)-1]
	c.order += 10
	d.Group, d.Order, d.Enabled = strconv.Itoa(c.group), strconv.Itoa(c.order), true
	p.details = append(p.details, d)
}

func (p *dialplanParser) start(se xml.StartElement) error {
	p.text.Reset()
	p.depth++
	attrs := map[string]string{}
	for _, a := range se.Attr {
		attrs[a.Name.Local] = a.Value
	}
	switch name := se.Name.Local; name {
	case "extension":
		p.cont = switchTrue(attrs["continue"])
	case "condition":
		return p.condition(se.Attr, attrs)
	case "regex":
		if len(p.open) == 0 || p.open[len(p.open)-1].regexMode == "" {
			return fmt.Errorf("<regex> outside of a <condition regex=…>")
		}
		return p.regex(se.Attr, attrs)
	case "expression":
		// switch_xml_child reads only a direct child of the <condition> or
		// <regex> that holds the test. Anything else is rejected rather than
		// crashing or overwriting another row.
		if p.test < 0 || p.test >= len(p.details) || p.testDepth != p.depth-1 {
			return fmt.Errorf("<expression> must be a single direct child of a <condition field=…> or <regex field=…>")
		}
	case "action", "anti-action":
		if len(p.open) == 0 {
			return fmt.Errorf("<%s> outside of any <condition>", name)
		}
		p.test = -1
		if name == "anti-action" && len(p.open) > 1 {
			return errNested
		}
		p.loop = 1
		if v, ok := attrs["loop"]; ok {
			p.loop = 0
			_, _ = fmt.Sscan(v, &p.loop) // atoi: 0 for what is no number
		}
		p.emit(DialplanDetail{Tag: name, Type: attrs["application"], Data: attrs["data"], Inline: switchTrue(attrs["inline"])})
	}
	return nil
}

// regex adds a <regex> test: a field, or else a datetime attribute.
func (p *dialplanParser) regex(list []xml.Attr, attrs map[string]string) error {
	p.test = -1
	d := DialplanDetail{Tag: "condition", Regex: p.open[len(p.open)-1].regexMode}
	if field, ok := attrs["field"]; ok {
		if d.Type, d.Data = field, attrs["expression"]; strings.TrimSpace(field) == "" {
			d.Type = blankField
		}
		p.emit(d)
		p.test = len(p.details) - 1
		p.testDepth = p.depth
		return nil
	}
	for _, a := range list {
		if !timeFieldTypes[a.Name.Local] {
			continue
		}
		if d.Type != "" {
			return fmt.Errorf("<regex> with several datetime attributes is not supported")
		}
		d.Type, d.Data = a.Name.Local, a.Value
	}
	if d.Type == "" {
		return fmt.Errorf("<regex> without a field is not supported")
	}
	p.emit(d)
	return nil
}

var errNested = errors.New("a <condition> within a <condition> goes on after a failure (break, anti-action, require-nested or a time next to a field), which is not supported")

func (p *dialplanParser) condition(list []xml.Attr, attrs map[string]string) error {
	brk := attrs["break"]
	c := &openCondition{group: p.groups, regexMode: strings.ToLower(strings.TrimSpace(attrs["regex"])),
		stops: brk == "" || strings.EqualFold(brk, "on-false")}
	if n := len(p.open); n > 0 {
		if _, set := attrs["require-nested"]; set || !c.stops || !p.open[n-1].stops || p.open[n-1].fieldOrTime {
			return errNested
		}
	}
	p.groups++
	p.open = append(p.open, c)
	p.test = -1

	field, hasField := attrs["field"]
	var times []xml.Attr
	for _, a := range list {
		if timeFieldTypes[a.Name.Local] {
			times = append(times, a)
		}
	}
	mode := ""
	switch {
	case c.regexMode != "":
		// Tests come from <regex> children; the break rule rides on a bare
		// marker row so it is not lost.
		p.emit(DialplanDetail{Tag: "condition", BreakOn: brk, Regex: c.regexMode})
		brk = ""
	case hasField:
		if strings.TrimSpace(field) == "" {
			field = blankField
		}
		if len(times) > 0 {
			if len(p.open) > 1 {
				return errNested
			}
			c.fieldOrTime, mode = true, FieldOrTime
		}
		p.emit(DialplanDetail{Tag: "condition", Type: field, Data: attrs["expression"], BreakOn: brk, Regex: mode})
		p.test = len(p.details) - 1
		p.testDepth = p.depth
		brk = ""
	case attrs["expression"] != "" || len(times) == 0:
		p.emit(DialplanDetail{Tag: "condition", BreakOn: brk})
		brk = ""
	}
	for _, a := range times {
		p.emit(DialplanDetail{Tag: "condition", Type: a.Name.Local, Data: a.Value, BreakOn: brk, Regex: mode})
		brk = ""
	}
	return nil
}

// maxLoop bounds loop="n".
const maxLoop = 100

func (p *dialplanParser) end(name string) {
	text := p.text.String()
	p.text.Reset()
	p.depth--
	switch name {
	case "condition":
		p.open = p.open[:len(p.open)-1]
		p.test = -1
	case "regex":
		p.test = -1
	case "expression":
		if p.test >= 0 && p.test < len(p.details) {
			p.details[p.test].Data = text
		}
		p.test = -1
	case "action", "anti-action":
		if len(p.details) == 0 {
			return
		}
		last := p.details[len(p.details)-1]
		if text != "" {
			last.Data = text
		}
		p.details = p.details[:len(p.details)-1]
		for range min(p.loop, maxLoop) {
			p.details = append(p.details, last)
		}
	}
}

// switchTrue is FreeSWITCH's switch_true.
func switchTrue(s string) bool {
	switch strings.ToLower(s) {
	case "yes", "on", "true", "t", "enabled", "active", "allow":
		return true
	}
	n, err := strconv.ParseFloat(s, 64)
	return err == nil && int(n) != 0
}
