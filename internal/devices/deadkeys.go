package devices

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"fusionpbx-migration/internal/model"
)

var (
	// parkKey is a key for a parking lot of 470_valet_park.xml.
	parkKey = regexp.MustCompile(`^(park\+.*|(park)?\*59\d\d(@.*)?)$`)
	// lampKey is a key whose lamp FusionPBX switches itself (the protocols of
	// blf_subscribe.lua and call_flow_subscribe.lua), not the state of a phone.
	lampKey = regexp.MustCompile(`^(flow|agent|dnd|forward|voicemail)\+`)
)

// reportDeadKeys names the keys of a phone that are imported and do less than
// on FusionPBX, in one finding of each kind.
func (t *translator) reportDeadKeys(d model.Device, mac string, keys map[string][]Key) {
	var park, lamp []string
	for category, list := range keys {
		for _, k := range list {
			value := strings.ToLower(strings.TrimSpace(k.Value))
			name := fmt.Sprintf("%s/%s (%s)", category, k.ID, k.Value)
			switch {
			case parkKey.MatchString(value):
				park = append(park, name)
			case lampKey.MatchString(value):
				lamp = append(lamp, name)
			}
		}
	}
	slices.Sort(park)
	slices.Sort(lamp)
	if len(park) > 0 {
		t.note(d, mac, "key", "park_keys", "", LevelWarning,
			"these keys park calls, which does not work after the migration: "+strings.Join(park, ", "))
	}
	if len(lamp) > 0 {
		t.note(d, mac, "key", "dark_lamp_keys", "", LevelWarning,
			"the lamp of these keys stays dark, because VoiceML shows the state of phones only: "+strings.Join(lamp, ", "))
	}
}
