package runtime

import (
	"log"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"fusionpbx-migration/internal/model"
)

// condGroup is one FusionPBX condition group: the condition rows (ANDed), the
// actions that run when they match, the anti-actions that run when they don't,
// and the break rule that controls whether evaluation continues to the next
// group. This mirrors FreeSWITCH mod_dialplan_xml, whose default break is
// on-false (conditions are ANDed; the first false one stops the extension) —
// verified against the built-in 890_local_extension.xml, where two condition
// groups both execute their actions.
type condGroup struct {
	conditions  []model.DialplanDetail
	actions     []model.DialplanDetail
	antiActions []model.DialplanDetail
	breakOn     string // on-false (default), on-true, always, never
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
			cg.conditions = append(cg.conditions, it.d)
			if it.d.BreakOn != "" {
				cg.breakOn = it.d.BreakOn
			}
		case "action":
			cg.actions = append(cg.actions, it.d)
		case "anti-action":
			cg.antiActions = append(cg.antiActions, it.d)
		default:
			log.Printf("[fusion-runtime] unknown dialplan detail tag %q (type=%q) ignored", it.d.Tag, it.d.Type)
		}
	}
	// rebuild in numeric group order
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

// matches evaluates a condition group: all condition rows must match (AND).
// A group with no condition rows (a bare <condition>) always matches.
func (cg condGroup) matches(c *Call, v *Vars) bool {
	if len(cg.conditions) == 0 {
		return true
	}
	for _, cond := range cg.conditions {
		if !matchCondition(cond.Type, cond.Data, c, v) {
			return false
		}
	}
	return true
}

// matchCondition evaluates one condition row. field is the condition field
// (destination_number, caller_id_number, a ${var} reference, a FreeSWITCH
// datetime attribute like wday/hour, …) and expression is a FreeSWITCH regex
// (search semantics; most FusionPBX patterns are anchored with ^…$). An empty
// expression matches.
func matchCondition(field, expression string, c *Call, v *Vars) bool {
	now := c.Now
	if now.IsZero() {
		now = time.Now()
	}

	// FreeSWITCH datetime attributes (year, mon, wday, hour, minute-of-day,
	// …) are evaluated by switch_xml_std_datetime_check semantics, not as
	// regexes — FusionPBX time conditions store them as condition types.
	if isTimeField(field) {
		return timeFieldMatch(field, expression, now)
	}

	// A ${strftime(FMT)} field expands to the formatted current time, which
	// the expression is then regex-matched against (legacy hand-written
	// conditions).
	if expanded, ok := expandStrftimeField(field, now); ok {
		if expression == "" {
			return true
		}
		re, err := regexp.Compile(expression)
		if err != nil {
			log.Printf("[fusion-runtime] condition %q has invalid regex %q (%v); treating as no-match", field, expression, err)
			return false
		}
		return re.MatchString(expanded)
	}

	// Resolve the subject value for the field.
	var subject string
	switch {
	case strings.HasPrefix(field, "${") && strings.HasSuffix(field, "}"):
		// field is itself a variable reference, e.g. ${user_exists}.
		name := field[2 : len(field)-1]
		subject, _ = v.Get(name)
	default:
		switch field {
		case "destination_number":
			subject = c.DestinationNumber
		case "caller_id_number":
			subject = c.CallerIDNumber
		case "caller_id_name":
			subject = c.CallerIDName
		case "context":
			subject = c.Context
		case "domain_name":
			subject = c.DomainName
		case "domain_uuid":
			subject = c.DomainUUID
		case "":
			// bare condition
			return true
		default:
			// Treat any other field as a channel/global variable name.
			if val, ok := v.Get(field); ok {
				subject = val
			} else {
				log.Printf("[fusion-runtime] condition field %q unknown and not a set variable; treating as no-match", field)
				return false
			}
		}
	}

	if expression == "" {
		return true
	}
	re, err := regexp.Compile(expression)
	if err != nil {
		log.Printf("[fusion-runtime] condition %q has invalid regex %q (%v); treating as no-match", field, expression, err)
		return false
	}
	return re.MatchString(subject)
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
		log.Printf("[fusion-runtime] unknown break %q; using on-false", cg.breakOn)
		return !matched
	}
}
