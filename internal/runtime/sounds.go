package runtime

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"fusionpbx-migration/internal/model"
)

// localStream is why hold music does not play.
const localStream = "is a local stream of the switch and has no URL"

// platformTones are the tones VoiceML plays, which it checks like this; one
// with path= reads a file.
var platformTones = regexp.MustCompile(`^[0-9A-Za-z%(),;:=.+*#-]+$`)

// resolveSound turns a sound reference of FusionPBX into TwiML: a URL, a
// phrase, a file of a domain's recording library (find_file.lua: the bare
// name, or its path below <recordings_dir>/<domain>) or one of the sounds
// FreeSWITCH comes with. problem says what is left out and why.
func resolveSound(cfg *model.Config, domainUUID, f string) (verbs []*Verb, problem string) {
	scheme, rest, isURL := strings.Cut(f, "://")
	switch {
	case f == "":
		return nil, ""
	case strings.HasPrefix(f, "phrase:"):
		name, _, _ := strings.Cut(strings.TrimPrefix(f, "phrase:"), ":")
		name, _, _ = strings.Cut(name, ",")
		if text, ok := phraseText[name]; ok {
			return sayText(text), ""
		}
		return resolvePhrase(cfg, domainUUID, name)
	case strings.HasPrefix(f, "say:"):
		return []*Verb{Say(strings.TrimPrefix(f, "say:"), "", "")}, ""
	case scheme == "http" || scheme == "https":
		return []*Verb{Play(f)}, ""
	case scheme == "http_cache" && strings.HasPrefix(rest, "http"):
		return []*Verb{Play(rest)}, ""
	case scheme == "silence_stream":
		ms, _, _ := strings.Cut(rest, ",")
		if n := atoiOr(ms, 0); n > 0 {
			return []*Verb{Pause((n + 999) / 1000)}, ""
		}
		return nil, ""
	case scheme == "tone_stream" && platformTones.MatchString(strings.ReplaceAll(rest, " ", "")) && !strings.Contains(strings.ToLower(rest), "path"):
		return []*Verb{Play(strings.ReplaceAll(f, " ", ""))}, ""
	case scheme == "local_stream":
		return nil, localStream
	case isURL:
		return nil, "is of a kind the platform cannot fetch"
	}
	dir, file := path.Split(f)
	if dir != "" {
		domainUUID = ""
		if i := slices.IndexFunc(cfg.Domains, func(d model.Domain) bool { return strings.EqualFold(d.Name, path.Base(dir)) }); i >= 0 {
			domainUUID = cfg.Domains[i].UUID
		}
	}
	for _, r := range cfg.Recordings {
		if domainUUID == "" || r.DomainUUID != domainUUID || r.Filename != file {
			continue
		}
		if r.MigratedURL == "" {
			return nil, "is a recording that was not uploaded (fusion-migrate media)"
		}
		return []*Verb{Play(r.MigratedURL)}, ""
	}
	if text, ok := phraseText[strings.TrimSuffix(file, path.Ext(file))]; ok {
		return sayText(text), ""
	}
	return nil, "is a file that is not in the recording library"
}

func sayText(text string) []*Verb {
	if text == "" {
		return nil
	}
	return []*Verb{Say(text, "", "")}
}

// resolvePhrase plays a phrase the user made (languages.lua): the recordings,
// sounds and pauses in it. The parts that cannot be played are left out.
func resolvePhrase(cfg *model.Config, domainUUID, uuid string) (verbs []*Verb, problem string) {
	i := slices.IndexFunc(cfg.Phrases, func(p model.Phrase) bool { return p.UUID == uuid && p.DomainUUID == domainUUID })
	if i < 0 {
		return nil, "is a phrase that is neither the domain's nor known to have a text"
	}
	phrase := cfg.Phrases[i]
	var problems []string
	for _, a := range phrase.Actions {
		data := strings.TrimSpace(a.Data)
		function := a.Function
		if file, ok := streamedFile(data); ok && (function == "play-file" || function == "execute") {
			data, function = file, "play-file" // a recording in the database
		}
		var ms int
		_, err := fmt.Sscanf(data, "sleep(%d)", &ms)
		switch {
		case function == "play-file" && !strings.HasPrefix(data, "phrase:"):
			part, partProblem := resolveSound(cfg, domainUUID, data)
			verbs = append(verbs, part...)
			if partProblem != "" {
				problems = append(problems, fmt.Sprintf("%q %s", data, partProblem))
			}
		case function == "execute" && err == nil:
			if seconds := (ms + 500) / 1000; seconds > 0 {
				verbs = append(verbs, Pause(seconds))
			}
		case function == "speak-text" && !strings.Contains(data, "$"):
			verbs = append(verbs, sayText(data)...)
		default:
			problems = append(problems, fmt.Sprintf("%s %q is not carried out", function, data))
		}
	}
	if len(problems) > 0 {
		problem = fmt.Sprintf("is the phrase %q, of which a part is missing: %s", phrase.Name, strings.Join(problems, "; "))
	}
	return verbs, problem
}

// streamfileCall matches FusionPBX's script for playing a recording, as an
// action's data and in the forms of a phrase: ${lua streamfile.lua file} and
// lua(streamfile.lua file).
var streamfileCall = regexp.MustCompile(`(?i)^(?:\$?\{?lua[ (])?\s*streamfile\.lua\s+(.*?)[)}]?$`)

// streamedFile is the file that a call of streamfile.lua plays.
func streamedFile(data string) (file string, ok bool) {
	m := streamfileCall.FindStringSubmatch(strings.TrimSpace(data))
	if m == nil {
		return "", false
	}
	return strings.TrimSpace(m[1]), true
}

// actStreamfile is streamfile.lua: what a dialplan has for a recording chosen
// as a destination.
func (e *exec) actStreamfile(data string) {
	file, ok := streamedFile(data)
	if !ok {
		e.note("lua %q names no file", data)
		return
	}
	if slept, _ := e.vars.Get("slept"); slept == "" || slept == "false" {
		e.add(Pause(1))
		if slept == "false" {
			e.vars.Set("slept", "true")
		}
	}
	e.playMedia(&e.verbs, file)
}

// playMedia adds one sound to dst. What cannot be played is left out: the
// platform would request a bare file name from the runtime, and an answer of
// 404 ends the call.
func (e *exec) playMedia(dst *[]*Verb, f string) {
	verbs, problem := resolveSound(e.sn.cfg, e.call.DomainUUID, strings.TrimSpace(f))
	if problem != "" {
		e.note("sound %q %s; skipped", f, problem)
	}
	*dst = append(*dst, verbs...)
}

// playbackFiles splits the playback application's data into its files.
func playbackFiles(data string) []string {
	data = strings.TrimSpace(data)
	loops := ""
	if strings.HasPrefix(data, "{") { // {loops=10}file
		var vars map[string]string
		data, vars = stripVars(data, "{")
		loops = strings.TrimSpace(vars["loops"])
	}
	var files []string
	switch {
	case strings.HasPrefix(data, "tone_stream://") || strings.HasPrefix(data, "silence_stream://"):
		files = []string{data} // commas belong to the tone
	case strings.HasPrefix(data, "file_string://"):
		_, rest, _ := strings.Cut(data, "://")
		files = strings.Split(rest, "!")
	default:
		files = strings.Split(data, ",")
	}
	if loops != "" {
		// mod_tone_stream reads the file handle's "loops" param and repeats
		// the tone; the other file interfaces ignore it. Its own ;loops=
		// in the spec is overridden by the param.
		for i, f := range files {
			if strings.HasPrefix(f, "tone_stream://") {
				if j := strings.Index(f, ";loops="); j >= 0 {
					f = f[:j]
				}
				files[i] = f + ";loops=" + loops
			}
		}
	}
	return files
}

// MissingSound is a sound callers will not hear.
type MissingSound struct {
	Sound   string
	Problem string
	UsedBy  []string
}

// playedFiles lists the sounds that an application plays.
func playedFiles(app, data string) []string {
	switch app = strings.ToLower(strings.TrimSpace(app)); app {
	case "playback", "play_file", "streamfile":
		return playbackFiles(data)
	case "phrase", "menu-play-sound":
		return []string{soundRef(app, strings.TrimSpace(data))}
	case "lua":
		if file, ok := streamedFile(data); ok {
			return []string{file}
		}
	}
	return nil
}

// MissingSounds lists the sounds of menus, ring groups, enabled conferences
// and enabled call flows and enabled dialplans that the runtime leaves out,
// sorted by name. The sounds
// of menu and mailbox options and destinations are among them; hold music and what
// depends on a variable of the call are not.
func MissingSounds(cfg *model.Config) []MissingSound {
	var out []MissingSound
	check := func(domainUUID, usedBy, f string) {
		f = strings.TrimSpace(f)
		_, problem := resolveSound(cfg, domainUUID, f)
		if problem == "" || problem == localStream {
			return
		}
		i := slices.IndexFunc(out, func(m MissingSound) bool { return m.Sound == f && m.Problem == problem })
		if i < 0 {
			i, out = len(out), append(out, MissingSound{Sound: f, Problem: problem})
		}
		if !slices.Contains(out[i].UsedBy, usedBy) {
			out[i].UsedBy = append(out[i].UsedBy, usedBy)
		}
	}
	checkApp := func(domainUUID, usedBy, app, data string) {
		domain := ""
		if i := slices.IndexFunc(cfg.Domains, func(d model.Domain) bool { return d.UUID == domainUUID }); i >= 0 {
			domain = cfg.Domains[i].Name
		}
		known := strings.NewReplacer("$${recordings_dir}", "/recordings", "${recordings_dir}", "/recordings",
			"$${domain_name}", domain, "${domain_name}", domain, "$${sounds_dir}", "/sounds", "${sounds_dir}", "/sounds")
		for _, f := range playedFiles(app, known.Replace(data)) {
			if !strings.Contains(path.Base(f), "$") {
				check(domainUUID, usedBy, f)
			}
		}
	}
	for _, m := range cfg.IVRMenus {
		for _, f := range []string{m.Greeting, m.GreetShort, m.InvalidSound, m.ExitSound} {
			check(m.DomainUUID, fmt.Sprintf("IVR menu %q", m.Name), f)
		}
		for _, opt := range m.Options {
			app, data := resolveIVROption(opt)
			checkApp(m.DomainUUID, fmt.Sprintf("IVR menu %q option %q", m.Name, opt.Digits), app, data)
		}
	}
	for _, box := range cfg.Voicemails {
		if !box.Enabled {
			continue
		}
		for _, o := range box.Options {
			app, data := vmOptionAction(o)
			checkApp(box.DomainUUID, mailboxOption(box, o), app, data)
		}
	}
	for _, g := range cfg.RingGroups {
		check(g.DomainUUID, fmt.Sprintf("ring group %q", g.Name), g.Greeting)
		checkApp(g.DomainUUID, fmt.Sprintf("ring group %q timeout destination", g.Name), g.TimeoutApp, g.TimeoutData)
	}
	for _, c := range cfg.Conferences {
		if !c.Enabled {
			continue // actConferenceCenter refuses a disabled center
		}
		check(c.DomainUUID, fmt.Sprintf("conference center %q", c.Name), c.Greeting)
	}
	for _, f := range cfg.CallFlows {
		if !f.Enabled {
			continue // actCallFlow refuses a disabled flow
		}
		check(f.DomainUUID, fmt.Sprintf("call flow %q", f.Name), f.Sound)
		check(f.DomainUUID, fmt.Sprintf("call flow %q", f.Name), f.AltSound)
		checkApp(f.DomainUUID, fmt.Sprintf("call flow %q destination", f.Name), f.FirstDestApp, f.FirstDestData)
		checkApp(f.DomainUUID, fmt.Sprintf("call flow %q destination", f.Name), f.AltDestApp, f.AltDestData)
	}
	for _, dp := range cfg.Dialplans {
		for _, d := range dp.Details {
			if dp.Enabled && d.Enabled && (d.Tag == "action" || d.Tag == "anti-action") {
				checkApp(dp.DomainUUID, fmt.Sprintf("dialplan %q", dp.Name), d.Type, d.Data)
			}
		}
	}
	slices.SortStableFunc(out, func(a, b MissingSound) int { return strings.Compare(a.Sound, b.Sound) })
	return out
}
