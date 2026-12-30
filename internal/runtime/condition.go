package runtime

import (
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // zones the host lacks: Debian 13 has no US/Eastern

	"fusionpbx-migration/internal/model"
)

// condGroup is one FusionPBX condition group: the condition rows, the
// actions that run when they match, the anti-actions that run when they
// don't, and the break rule that controls whether evaluation continues to
// the next group. This mirrors FreeSWITCH mod_dialplan_xml, whose default
// break is on-false (the first false condition stops the extension) —
// verified against the built-in 890_local_extension.xml, where two condition
// groups both execute their actions.
type condGroup struct {
	conditions  []model.DialplanDetail
	actions     []model.DialplanDetail
	antiActions []model.DialplanDetail
	breakOn     string // on-false (default), on-true, always, never
	regexMode   string // "" (AND of rows), all, any, xor (<condition regex=…>), model.FieldOrTime
}

// groupDetails orders a dialplan's details into condition groups. Details are
// ordered by (group numeric, then original slice order). FreeSWITCH evaluates
// groups top-to-bottom within an extension.
func groupDetails(details []model.DialplanDetail) []condGroup {
	type keyed struct {
		idx int
		g   int
		d   model.DialplanDetail
	}
	items := make([]keyed, 0, len(details))
	for i, d := range details {
		g := 0
		if n, err := strconv.Atoi(strings.TrimSpace(d.Group)); err == nil {
			g = n
		}
		items = append(items, keyed{i, g, d})
	}
	sort.SliceStable(items, func(a, b int) bool {
		if items[a].g != items[b].g {
			return items[a].g < items[b].g
		}
		return items[a].idx < items[b].idx
	})

	byGroup := map[int]*condGroup{}
	order := []int{}
	for _, it := range items {
		if !it.d.Enabled {
			continue
		}
		cg, ok := byGroup[it.g]
		if !ok {
			cg = &condGroup{}
			byGroup[it.g] = cg
			order = append(order, it.g)
		}
		switch it.d.Tag {
		case "condition":
			if it.d.BreakOn != "" {
				cg.breakOn = it.d.BreakOn
			}
			if it.d.Regex != "" {
				cg.regexMode = strings.ToLower(it.d.Regex)
				if it.d.Type == "" {
					continue // the <condition regex=…> marker row itself
				}
			}
			cg.conditions = append(cg.conditions, it.d)
		case "action":
			cg.actions = append(cg.actions, it.d)
		case "anti-action":
			cg.antiActions = append(cg.antiActions, it.d)
		default:
			logf("unknown dialplan detail tag %q (type=%q) ignored", it.d.Tag, it.d.Type)
		}
	}
	sort.Ints(order)
	out := make([]condGroup, 0, len(order))
	for _, g := range order {
		cg := byGroup[g]
		if cg.breakOn == "" {
			cg.breakOn = "on-false"
		}
		out = append(out, *cg)
	}
	return out
}

// matches evaluates a condition group and returns the regex captures the
// group's actions may reference as $0…$9 (nil when no captures may be
// substituted). FreeSWITCH substitutes $N in a <condition>'s <action> data
// only when that condition had a field and its regex expression contained
// '('; in FusionPBX's row model the group's actions sit on its last regex
// condition row (time rows carry no captures and do not clear them). For
// regex="any"/"xor" the deciding row's captures are used when it is a '('
// regex. regex="any" needs one row, "xor" exactly one, "all"/"" every row.
//
// timeOnly tells that a field failed and the times next to it matched: the
// actions run, but the condition does not count as a match that ends the hunt.
func (cg condGroup) matches(c *Call, v *Vars, loc, serverLoc *time.Location) (ok bool, caps []string, timeOnly bool) {
	if cg.regexMode != model.FieldOrTime {
		ok, caps = cg.rowsMatch(c, v, loc, serverLoc)
		return ok, caps, false
	}
	field, times := cg, cg
	field.regexMode, times.regexMode = "", ""
	isTime := func(d model.DialplanDetail) bool { return isTimeField(d.Type) }
	field.conditions = slices.DeleteFunc(slices.Clone(cg.conditions), isTime)
	times.conditions = slices.DeleteFunc(slices.Clone(cg.conditions), func(d model.DialplanDetail) bool { return !isTime(d) })
	if ok, caps = field.rowsMatch(c, v, loc, serverLoc); ok {
		return true, caps, false
	}
	ok, _ = times.rowsMatch(c, v, loc, serverLoc)
	return ok, nil, ok
}

func (cg condGroup) rowsMatch(c *Call, v *Vars, loc, serverLoc *time.Location) (bool, []string) {
	if len(cg.conditions) == 0 {
		return true, nil
	}
	var caps []string
	switch cg.regexMode {
	case "any":
		for _, cond := range cg.conditions {
			ok, cc := matchCondition(cond.Type, cond.Data, c, v, loc, serverLoc)
			if ok {
				return true, substitutableCaps(cond, cc, v)
			}
		}
		return false, nil
	case "xor":
		hits := 0
		for _, cond := range cg.conditions {
			ok, cc := matchCondition(cond.Type, cond.Data, c, v, loc, serverLoc)
			if ok {
				hits++
				caps = substitutableCaps(cond, cc, v)
			}
		}
		if hits == 1 {
			return true, caps
		}
		return false, nil
	default: // "", "all"
		for _, cond := range cg.conditions {
			ok, cc := matchCondition(cond.Type, cond.Data, c, v, loc, serverLoc)
			if !ok {
				return false, nil
			}
			if cc != nil {
				caps = substitutableCaps(cond, cc, v)
			}
		}
		return true, caps
	}
}

// substitutableCaps returns cc when a matched condition row substitutes $N in
// its actions' data, and nil when FreeSWITCH would not run
// switch_perform_substitution: mod_dialplan_xml requires a field and '(' in
// the (expanded) expression (mod_dialplan_xml.c:544 on v1.11.4). Bare
// conditions and datetime attributes (cc == nil) never contribute captures.
func substitutableCaps(cond model.DialplanDetail, cc []string, v *Vars) []string {
	if cc == nil || cond.Type == "" {
		return nil
	}
	expr := cond.Data
	if strings.Contains(expr, "${") {
		expr = v.Expand(expr)
	}
	if !strings.Contains(expr, "(") {
		return nil
	}
	return cc
}

// regexCache memoizes compiled dialplan expressions (they are evaluated on
// every call); a compile failure is cached as nil.
var regexCache sync.Map // string → *model.Expression (nil = invalid)

func compileRegex(expr string) *model.Expression {
	if re, ok := regexCache.Load(expr); ok {
		r, _ := re.(*model.Expression)
		return r
	}
	re, err := model.CompileExpression(expr)
	if err != nil {
		logf("invalid regex %q (%v); treating as no-match (the migration report lists it)", expr, err)
		regexCache.Store(expr, (*model.Expression)(nil))
		return nil
	}
	regexCache.Store(expr, re)
	return re
}

// matchCondition evaluates one condition row. field is the condition field
// (destination_number, caller_id_number, a ${var} reference, a FreeSWITCH
// datetime attribute like wday/hour, …) and expression is a FreeSWITCH regex
// (search semantics; most FusionPBX patterns are anchored with ^…$). An empty
// expression matches. The returned captures are the regex submatches
// ($0 = whole match), nil when no regex ran.
func matchCondition(field, expression string, c *Call, v *Vars, loc, serverLoc *time.Location) (bool, []string) {
	base := c.Now
	if base.IsZero() {
		base = time.Now()
	}
	now, serverNow := base, base
	if loc != nil {
		now = base.In(loc)
	}
	if serverLoc != nil {
		serverNow = base.In(serverLoc)
	}

	// FreeSWITCH datetime attributes (year, mon, wday, hour, minute-of-day,
	// …) are evaluated by switch_xml_std_datetime_check semantics, not as
	// regexes — FusionPBX time conditions store them as condition types.
	if isTimeField(field) {
		return timeFieldMatchAt(field, expression, now, serverNow), nil
	}

	subject := ""
	switch {
	case field == "":
		return true, nil // bare condition
	case strings.Contains(field, "$"):
		// field is expanded like switch_channel_expand_variables: ${...} and
		// $${...} expand, while bare $name without braces stays literal.
		subject = v.Expand(field)
	default:
		// A field without '$' is a caller-profile field only (never a bare
		// channel variable name), matched case-insensitively.
		subject = profileFieldValue(strings.ToLower(field), c, v)
	}

	if expression == "" {
		return true, nil
	}
	var re *model.Expression
	if strings.Contains(expression, "${") {
		// Variables in the expression (^\Q${caller_id_number}\E$) are expanded
		// too. The result differs per call, so it stays out of the cache.
		expression = v.Expand(expression)
		var err error
		if re, err = model.CompileExpression(expression); err != nil {
			logf("invalid regex %q (%v); treating as no-match", expression, err)
		}
	} else {
		re = compileRegex(expression)
	}
	if re == nil {
		return false, nil
	}
	m := re.FindStringSubmatch(subject)
	if m == nil {
		return false, nil
	}
	return true, m
}

// profileFieldValue ports switch_caller_get_field_by_name (src/switch_caller.c
// on v1.11.4) for the caller-profile fields this runtime models: names match
// case-insensitively and unknown names yield "" (there is no fallback to
// channel variables for bare field names — domain_name, domain_uuid and
// call_uuid are channel variables in FreeSWITCH, tested via ${...}).
func profileFieldValue(lowerName string, c *Call, v *Vars) string {
	switch lowerName {
	case "destination_number":
		return c.DestinationNumber
	case "caller_id_number", "ani":
		return c.CallerIDNumber
	case "caller_id_name":
		return c.callerName()
	case "context":
		return c.Context
	case "uuid":
		return c.CallSid
	case "username", "dialplan", "aniii", "network_addr", "rdnis", "source",
		"transfer_source", "chan_name", "orig_caller_id_name", "orig_caller_id_number",
		"callee_id_name", "callee_id_number":
		// Mirrored in channel variables when present; unset is "" as in
		// FreeSWITCH's NULL -> "" fallback.
		val, _ := v.Get(lowerName)
		return val
	}
	return ""
}

// captureRef is a reference to a capture, $1 or ${1}.
var captureRef = regexp.MustCompile(`\$(?:[0-9]+|\{[0-9]+\})`)

// substituteCaptures replaces $0, $1, … and ${1} in action data with the
// matching condition's regex captures (FreeSWITCH switch_perform_substitution).
// A reference to a missing group becomes empty. ${…} and $${…} variable
// references are left for expansion at execution time.
func substituteCaptures(data string, caps []string) string {
	return captureRef.ReplaceAllStringFunc(data, func(ref string) string {
		n, err := strconv.Atoi(strings.Trim(ref, "${}"))
		if err != nil || n >= len(caps) {
			return ""
		}
		return caps[n]
	})
}

// shouldStop applies the break rule after a group has been evaluated. matched
// is whether the group's conditions were true.
func (cg condGroup) shouldStop(matched bool) bool {
	switch cg.breakOn {
	case "on-true":
		return matched
	case "always":
		return true
	case "never":
		return false
	case "on-false", "":
		return !matched
	default:
		logf("unknown break %q; using on-false", cg.breakOn)
		return !matched
	}
}

// locationCache memoizes time.LoadLocation (zoneinfo parsing is not free).
var locationCache sync.Map // name → *time.Location (nil = unknown)

func loadLocation(name string) *time.Location {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	if l, ok := locationCache.Load(name); ok {
		loc, _ := l.(*time.Location)
		return loc
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		logf("unknown time zone %q (%v); using the runtime default", name, err)
		locationCache.Store(name, (*time.Location)(nil))
		return nil
	}
	locationCache.Store(name, loc)
	return loc
}
