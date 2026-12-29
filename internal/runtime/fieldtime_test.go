package runtime

import (
	"strings"
	"testing"
	"time"

	"fusionpbx-migration/internal/model"
)

// parse_exten runs the actions of a condition with a field and datetime
// attributes when the field or all the times match. After a match by the time
// alone the hunt goes on.
func TestConditionWithFieldAndTime(t *testing.T) {
	details, _, err := model.ParseDialplanXML(`<extension name="x">
		<condition field="destination_number" expression="^(1)00$" hour="9-17" wday="2-6">
			<action application="set" data="hit=yes$1" inline="true"/></condition></extension>`)
	if err != nil {
		t.Fatal(err)
	}
	next, _, err := model.ParseDialplanXML(`<extension name="y"><condition>
		<action application="playback" data="http://cdn/${hit}.wav"/></condition></extension>`)
	if err != nil {
		t.Fatal(err)
	}
	tuesday, sunday := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, dest string
		at         time.Time
		played     string // "" when the first dialplan ended the hunt
	}{
		{"both", "100", tuesday.Add(12 * time.Hour), ""},
		{"field only", "100", tuesday.Add(20 * time.Hour), ""},
		{"time only", "200", tuesday.Add(12 * time.Hour), "http://cdn/yes$1.wav"},
		{"one of two times", "200", sunday.Add(12 * time.Hour), "http://cdn/.wav"},
		{"neither", "200", tuesday.Add(20 * time.Hour), "http://cdn/.wav"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := interp(&model.Config{
				Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
				Dialplans: []model.Dialplan{
					{UUID: "x", DomainUUID: "d1", Context: "public", Order: "10", Enabled: true, Details: details},
					{UUID: "y", DomainUUID: "d1", Context: "public", Order: "20", Enabled: true, Details: next},
				},
			})
			in.Now = func() time.Time { return tc.at }
			in.ServerLocation = time.UTC
			c := destCall(tc.dest)
			c.Context, c.Now = "public", tc.at
			out := string(in.RunVoice(c, ""))
			if tc.played == "" && strings.Contains(out, "<Play>") || !strings.Contains(out, tc.played) {
				t.Errorf("TwiML = %s, want %q played", out, tc.played)
			}
		})
	}
}
