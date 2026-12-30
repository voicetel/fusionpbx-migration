package devices

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
)

// recentSettings are the names VoiceML Apps accepts after v0.22.4 only.
var recentSettings = []string{
	"daylight_savings_start_time", "daylight_savings_start_weekday",
	"daylight_savings_stop_month", "daylight_savings_stop_day", "daylight_savings_stop_weekday", "daylight_savings_stop_time",
}

// resultUnknown stands for a phone whose request got no answer: it may have
// been made, so the ledger keeps it.
const resultUnknown = "unknown"

// refusal reports whether the API answered that it did not do what was asked.
func refusal(err error) bool {
	var answer *apiFailure
	return errors.As(err, &answer) && answer.status < 500 && answer.status != http.StatusTooManyRequests
}

// importOrDowngrade imports the phones, and those that are refused once more
// without the recent settings, if they have any: VoiceML Apps refuses a phone
// for one name it does not know, and does not say which. A phone refused for
// another reason is refused again, with that reason.
func (c *Client) importOrDowngrade(devices []ImportDevice) ([]importResult, string, error) {
	results, warning, err := c.importDevices(devices)
	if err != nil {
		return nil, "", err
	}
	refused := map[string]int{}
	for i, r := range results {
		if r.Result == "refused" {
			refused[strings.ToLower(strings.TrimSpace(r.MAC))] = i
		}
	}
	var again []ImportDevice
	for _, d := range devices {
		if _, ok := refused[d.MAC]; !ok {
			continue
		}
		settings := maps.Clone(d.Settings)
		for _, name := range recentSettings {
			delete(settings, name)
		}
		if len(settings) < len(d.Settings) {
			d.Settings = settings
			again = append(again, d)
		}
	}
	if len(again) == 0 {
		return results, warning, nil
	}
	second, secondWarning, err := c.importDevices(again)
	if err != nil {
		// The first answer stands for the other phones of the batch.
		for _, d := range again {
			if !refusal(err) {
				results[refused[d.MAC]].Result = resultUnknown
			}
			results[refused[d.MAC]].Reason += fmt.Sprintf(" (sent again without the end of daylight saving: %v)", err)
		}
		return results, warning, nil
	}
	for _, r := range second {
		i, ok := refused[strings.ToLower(strings.TrimSpace(r.MAC))]
		if !ok {
			continue
		}
		if r.Result == "created" || r.Result == "updated" {
			r.Warnings = append(r.Warnings, "sent without the hour and weekday on which daylight saving starts and the date on which it ends, which this VoiceML Apps does not accept: run devices again after its update")
		}
		results[i] = r
	}
	if warning == "" {
		warning = secondWarning
	}
	return results, warning, nil
}
