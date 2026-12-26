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
// FreeSWITCH comes with. The verb is nil when there is nothing to play;
// problem says why, unless that is as it should be.
func resolveSound(cfg *model.Config, domainUUID, f string) (verb *Verb, problem string) {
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
		return nil, "is a FreeSWITCH phrase with no text equivalent"
	case strings.HasPrefix(f, "say:"):
		return Say(strings.TrimPrefix(f, "say:"), "", ""), ""
	case scheme == "http" || scheme == "https":
		return Play(f), ""
	case scheme == "http_cache" && strings.HasPrefix(rest, "http"):
		return Play(rest), ""
	case scheme == "silence_stream":
		ms, _, _ := strings.Cut(rest, ",")
		if n := atoiOr(ms, 0); n > 0 {
			return Pause((n + 999) / 1000), ""
		}
		return nil, ""
	case scheme == "tone_stream" && platformTones.MatchString(rest) && !strings.Contains(strings.ToLower(rest), "path"):
		return Play(f), ""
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
		return Play(r.MigratedURL), ""
	}
	if text, ok := phraseText[strings.TrimSuffix(file, path.Ext(file))]; ok {
		return sayText(text), ""
	}
	return nil, "is a file that is not in the recording library"
}

func sayText(text string) *Verb {
	if text == "" {
		return nil
	}
	return Say(text, "", "")
}

// playMedia adds one sound to dst. What cannot be played is left out: the
// platform would request a bare file name from the runtime, and an answer of
// 404 ends the call.
func (e *exec) playMedia(dst *[]*Verb, f string) {
	verb, problem := resolveSound(e.sn.cfg, e.call.DomainUUID, strings.TrimSpace(f))
	if problem != "" {
		e.note("sound %q %s; skipped", f, problem)
	}
	if verb != nil {
		*dst = append(*dst, verb)
	}
}

// playbackFiles splits the playback application's data into its files.
func playbackFiles(data string) []string {
	data = strings.TrimSpace(data)
	if strings.HasPrefix(data, "{") { // {loops=10}file
		if _, file, ok := strings.Cut(data, "}"); ok {
			data = file
		}
	}
	if strings.HasPrefix(data, "tone_stream://") || strings.HasPrefix(data, "silence_stream://") {
		return []string{data} // commas belong to the tone
	}
	if files, ok := strings.CutPrefix(data, "file_string://"); ok {
		return strings.Split(files, "!")
	}
	return strings.Split(data, ",")
}

// MissingSound is a sound callers will not hear.
type MissingSound struct {
	Sound   string
	Problem string
	UsedBy  []string
}

// MissingSounds lists the sounds of menus, ring groups, conferences, call flows and
// enabled dialplans that the runtime leaves out, sorted by name. Hold
// music and what depends on a variable of the call are not in it.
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
	for _, m := range cfg.IVRMenus {
		for _, f := range []string{m.Greeting, m.GreetShort, m.InvalidSound, m.ExitSound} {
			check(m.DomainUUID, fmt.Sprintf("IVR menu %q", m.Name), f)
		}
	}
	for _, g := range cfg.RingGroups {
		check(g.DomainUUID, fmt.Sprintf("ring group %q", g.Name), g.Greeting)
	}
	for _, c := range cfg.Conferences {
		check(c.DomainUUID, fmt.Sprintf("conference center %q", c.Name), c.Greeting)
	}
	for _, f := range cfg.CallFlows {
		check(f.DomainUUID, fmt.Sprintf("call flow %q", f.Name), f.Sound)
		check(f.DomainUUID, fmt.Sprintf("call flow %q", f.Name), f.AltSound)
	}
	for _, dp := range cfg.Dialplans {
		domain := ""
		if i := slices.IndexFunc(cfg.Domains, func(d model.Domain) bool { return d.UUID == dp.DomainUUID }); i >= 0 {
			domain = cfg.Domains[i].Name
		}
		known := strings.NewReplacer("$${recordings_dir}", "/recordings", "${recordings_dir}", "/recordings",
			"$${domain_name}", domain, "${domain_name}", domain, "$${sounds_dir}", "/sounds", "${sounds_dir}", "/sounds")
		for _, d := range dp.Details {
			if !dp.Enabled || !d.Enabled || d.Tag != "action" && d.Tag != "anti-action" || !strings.EqualFold(strings.TrimSpace(d.Type), "playback") {
				continue
			}
			for _, f := range playbackFiles(known.Replace(d.Data)) {
				if !strings.Contains(path.Base(f), "$") {
					check(dp.DomainUUID, fmt.Sprintf("dialplan %q", dp.Name), f)
				}
			}
		}
	}
	slices.SortStableFunc(out, func(a, b MissingSound) int { return strings.Compare(a.Sound, b.Sound) })
	return out
}
