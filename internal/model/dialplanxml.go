package model

import (
	"encoding/xml"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// ParseDialplanXML decodes the raw <extension> XML that FusionPBX apps store
// in v_dialplans.dialplan_xml into the same DialplanDetail rows that
// v_dialplan_details would carry. Several apps reach the switch ONLY through
// this column — call flows (call_flow_edit.php writes two conditions with no
// detail rows) and destinations (destination_edit.php) — so without this
// parser their dialplans migrate empty and silently do nothing at runtime.
//
// Mapping rules (mirroring the FusionPBX dialplan editor's own XML→rows
// importer):
//   - Each <condition> element becomes one condition group, numbered
//     sequentially from 0. A condition with no field attribute defaults to
//     destination_number (mod_dialplan_xml's default).
//   - <action>/<anti-action> children keep document order within their group
//     via order values incrementing by 10 (the editor's convention).
//   - Attribute values (expression, break, data) are kept verbatim so the
//     runtime sees exactly what FreeSWITCH would have.
//
// The returned continue flag reflects the extension's continue="true"
// attribute (keep evaluating further dialplans after a match).
func ParseDialplanXML(raw string) (details []DialplanDetail, continueFlag bool, err error) {
	dec := xml.NewDecoder(strings.NewReader(raw))
	group := -1
	order := 0
	emit := func(tag, typ, data, brk string, inline bool) {
		order += 10
		details = append(details, DialplanDetail{
			Group:   strconv.Itoa(group),
			Order:   strconv.Itoa(order),
			Tag:     tag,
			Type:    typ,
			Data:    data,
			Inline:  inline,
			BreakOn: brk,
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
			var field, expr, brk string
			for _, a := range se.Attr {
				switch a.Name.Local {
				case "field":
					field = a.Value
				case "expression":
					expr = a.Value
				case "break":
					brk = a.Value
				}
			}
			if strings.TrimSpace(field) == "" {
				field = "destination_number"
			}
			emit("condition", field, expr, brk, false)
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
			emit(se.Name.Local, app, data, "", inline)
		}
	}
	if group < 0 {
		return nil, false, fmt.Errorf("no <condition> element found")
	}
	return details, continueFlag, nil
}
