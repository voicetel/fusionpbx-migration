package runtime

import "strings"

// translate runs "<number> [<profile>]" through a number translation
// (mod_translate): the first rule that matches makes the new number, in which
// variables are expanded. ok is false when there is no such profile or no
// rule matches.
func (v *Vars) translate(args string) (number string, ok bool) {
	f := strings.Fields(args)
	if len(f) == 0 {
		return "", false
	}
	profile := "US"
	if len(f) > 1 {
		profile = f[1]
	}
	rules, found := v.translations[profile]
	if !found {
		logf("number translation %q does not exist; %q is not translated", profile, f[0])
		return "", false
	}
	for _, r := range rules {
		re := compileRegex(r.Regex)
		if re == nil {
			continue
		}
		if m := re.FindStringSubmatch(f[0]); m != nil {
			return v.Expand(substituteCaptures(r.Replace, m)), true
		}
	}
	return "", false
}

// actTranslate is the translate application: it leaves the result in
// ${translated}, or removes that variable when there is none.
func (e *exec) actTranslate(data string) {
	if strings.TrimSpace(data) == "" {
		return
	}
	number, ok := e.vars.translate(data)
	if !ok {
		e.note("translate %q has no result", data)
		e.vars.Unset("translated")
		return
	}
	e.vars.Set("translated", number)
}
