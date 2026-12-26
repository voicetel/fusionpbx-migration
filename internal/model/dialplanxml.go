package model

import (
	"encoding/xml"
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
//   - Each <condition> element becomes one condition group, numbered
//     sequentially from 0.
//   - A condition's field/expression pair becomes one condition row. A
//     condition without a field attribute always passes, whatever its
//     expression ("Absolute Condition"); field="" tests an empty string.
//   - Every FreeSWITCH datetime attribute on the element (wday, hour,
//     time-of-day, date-time, …) becomes its own condition row of that type;
//     mod_dialplan_xml ANDs them with the field test, as the group does.
//   - A <condition regex="all|any|xor"> carries its tests as <regex
//     field=… expression=…/> children; each child becomes a condition row
//     tagged with the group's Regex mode.
//   - <action>/<anti-action> children keep document order within their group
//     via order values incrementing by 10 (the editor's convention).
//   - An enabled="false" attribute has no effect: mod_dialplan_xml does not
//     read it. FusionPBX leaves disabled rows out when it writes the XML, so
//     it only occurs in XML typed by hand, where the switch runs the element.
//   - Attribute values (expression, break, data) are kept verbatim so the
//     runtime sees exactly what FreeSWITCH would have.
//
// The returned continue flag reflects the extension's continue="true"
// attribute (keep evaluating further dialplans after a match).
func ParseDialplanXML(raw string) (details []DialplanDetail, continueFlag bool, err error) {
	dec := xml.NewDecoder(strings.NewReader(raw))
	group := -1
	order := 0
	regexMode := ""
	emit := func(tag, typ, data, brk, mode string, inline bool) {
		order += 10
		details = append(details, DialplanDetail{
			Group:   strconv.Itoa(group),
			Order:   strconv.Itoa(order),
			Tag:     tag,
			Type:    typ,
			Data:    data,
			Inline:  inline,
			BreakOn: brk,
			Regex:   mode,
			Enabled: true,
		})
	}
	for {
		tok, tokErr := dec.Token()
		if tokErr == io.EOF {
			break
		}
		if tokErr != nil {
			return nil, false, tokErr
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch se.Name.Local {
		case "extension":
			for _, a := range se.Attr {
				if a.Name.Local == "continue" && strings.EqualFold(a.Value, "true") {
					continueFlag = true
				}
			}
		case "condition":
			group++
			order = 0
			regexMode = ""
			var field, expr, brk string
			hasField := false
			type attr struct{ k, v string }
			var timeAttrs []attr
			for _, a := range se.Attr {
				switch a.Name.Local {
				case "field":
					field, hasField = a.Value, true
				case "expression":
					expr = a.Value
				case "break":
					brk = a.Value
				case "regex":
					regexMode = strings.ToLower(strings.TrimSpace(a.Value))
				default:
					if timeFieldTypes[a.Name.Local] {
						timeAttrs = append(timeAttrs, attr{a.Name.Local, a.Value})
					}
				}
			}
			switch {
			case regexMode != "":
				// Tests come from <regex> children; the break rule rides
				// on a bare marker row so it is not lost.
				emit("condition", "", "", brk, regexMode, false)
			case hasField || expr != "" || len(timeAttrs) == 0:
				switch {
				case !hasField:
					field, expr = "", ""
				case strings.TrimSpace(field) == "":
					field = blankField
				}
				emit("condition", field, expr, brk, "", false)
				brk = ""
			}
			for _, ta := range timeAttrs {
				emit("condition", ta.k, ta.v, brk, "", false)
				brk = ""
			}
		case "regex":
			if group < 0 || regexMode == "" {
				return nil, false, fmt.Errorf("<regex> outside of a <condition regex=…>")
			}
			var field, expr string
			for _, a := range se.Attr {
				switch a.Name.Local {
				case "field":
					field = a.Value
				case "expression":
					expr = a.Value
				}
			}
			emit("condition", field, expr, "", regexMode, false)
		case "action", "anti-action":
			if group < 0 {
				return nil, false, fmt.Errorf("<%s> outside of any <condition>", se.Name.Local)
			}
			var app, data string
			var inline bool
			for _, a := range se.Attr {
				switch a.Name.Local {
				case "application":
					app = a.Value
				case "data":
					data = a.Value
				case "inline":
					inline = strings.EqualFold(a.Value, "true")
				}
			}
			emit(se.Name.Local, app, data, "", "", inline)
		}
	}
	if group < 0 {
		return nil, false, fmt.Errorf("no <condition> element found")
	}
	return details, continueFlag, nil
}
