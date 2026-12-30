package runtime

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

func TestConferencePINOfAnotherCenter(t *testing.T) {
	cfg := rcfg(dp("cc", "public", "10",
		detail("0", "condition", "destination_number", `^(3000)(\d{0,20})$`, ""),
		detail("0", "action", "set", "destination_number=$1", ""),
		detail("0", "action", "set", "pin_number=$2", ""),
		detail("0", "action", "lua", "app.lua conference_center", ""),
	))
	room := func(id, pin string) model.ConferenceRoom {
		return model.ConferenceRoom{UUID: id, ParticipantPIN: pin, Mute: true, Enabled: true}
	}
	off := room("off", "3333")
	off.Enabled = false
	cfg.Conferences = []model.Conference{
		{UUID: "other", DomainUUID: "d1", Extension: "3001", Enabled: true,
			Rooms: []model.ConferenceRoom{room("theirs", "1111"), room("shadowed", "2222"), off}},
		{UUID: "own", DomainUUID: "d1", Extension: "3000", Enabled: true,
			Rooms: []model.ConferenceRoom{room("ours", "2222")}},
		{UUID: "foreign", DomainUUID: "d2", Extension: "3000", Enabled: true,
			Rooms: []model.ConferenceRoom{room("foreign", "4444")}},
	}
	for pin, want := range map[string]string{"1111": "--theirs<", "2222": "--ours<", "3333": "", "4444": ""} {
		got := body(rinterp(cfg).RunVoice(destCall("3000"+pin), ""))
		if want == "" {
			if strings.Contains(got, "<Conference") || !strings.Contains(got, "/confpin?") {
				t.Errorf("PIN %s was accepted: %s", pin, got)
			}
			continue
		}
		if !strings.Contains(got, want) || !strings.Contains(got, `muted="true"`) {
			t.Errorf("PIN %s: want room %s, got %s", pin, want, got)
		}
	}
}
