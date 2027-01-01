package devices

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
)

// recentSettings are the names VoiceML Apps accepts after v0.22.4 only, in the
// steps in which it took them, the newest first.
var recentSettings = [][]string{
	{
		"analog_headset_option", "headset_mode",
		"ldap_base", "ldap_call_in_lookup", "ldap_dial_lookup", "ldap_display_name", "ldap_enable", "ldap_host",
		"ldap_max_hits", "ldap_name_attr", "ldap_name_filter", "ldap_numb_attr", "ldap_number_filter", "ldap_port",
		"ldap_sort", "ldap_user", "ldap_version",
		"vlan_pc_port_id", "vlan_port_id",
	},
	{
		"daylight_savings_start_time", "daylight_savings_start_weekday",
		"daylight_savings_stop_day", "daylight_savings_stop_month", "daylight_savings_stop_time", "daylight_savings_stop_weekday",
	},
}

// resultUnknown stands for a phone whose request got no answer: it may have
// been made, so the ledger keeps it.
const resultUnknown = "unknown"

// refusal reports whether the API answered that it did not do what was asked.
func refusal(err error) bool {
	var answer *apiFailure
	return errors.As(err, &answer) && answer.status < 500 && answer.status != http.StatusTooManyRequests
}

// unknownListField reports whether an old VoiceML Apps refused the telephone
// book lists in an import because it does not know their fields.
func unknownListField(err error) bool {
	var answer *apiFailure
	if !errors.As(err, &answer) || answer.status != http.StatusBadRequest {
		return false
	}
	message := strings.ToLower(answer.message)
	if !strings.Contains(message, "unknown field") {
		return false
	}
	return strings.Contains(message, "extensions") || strings.Contains(message, "phone_books")
}

// importOrDowngrade imports the phones, and those that are refused again
// without the recent settings they have, step by step: VoiceML Apps refuses a
// phone for one name it does not know, and does not say which. A phone refused
// for another reason is refused again, with that reason. The phone book lists
// are sent with the first request only, and an older server that refuses
// their fields is retried without them.
func (c *Client) importOrDowngrade(devices []ImportDevice, lists *importLists) ([]importResult, string, importListAnswer, error) {
	first := true
	sentLists := lists != nil && (len(lists.extensions) > 0 || len(lists.phoneBooks) > 0)
	var listAnswer importListAnswer
	post := func(ds []ImportDevice) ([]importResult, string, error) {
		payload := ImportPayload{Devices: ds}
		include := first && sentLists
		first = false
		if include {
			payload.Extensions = lists.extensions
			payload.PhoneBooks = lists.phoneBooks
		}
		out, err := c.postImport(payload)
		if err != nil {
			if include && unknownListField(err) {
				listAnswer.unsupported = true
				out, err = c.postImport(ImportPayload{Devices: ds})
				if err != nil {
					return nil, "", err
				}
			} else {
				return nil, "", err
			}
		} else if include {
			listAnswer = listAnswerFrom(out)
		}
		if len(out.Results) != len(ds) {
			return nil, "", fmt.Errorf("import of %d phones answered %d results", len(ds), len(out.Results))
		}
		return out.Results, out.Warning, nil
	}
	results, warning, err := post(devices)
	if err != nil {
		return nil, "", listAnswer, err
	}
	position := map[string]int{}
	for i, r := range results {
		position[strings.ToLower(strings.TrimSpace(r.MAC))] = i
	}
	devices = slices.Clone(devices)
	left := map[string][]string{} // names left out, by MAC
	for _, names := range recentSettings {
		var again []ImportDevice
		for i, d := range devices {
			if at, ok := position[d.MAC]; !ok || results[at].Result != "refused" {
				continue
			}
			settings := maps.Clone(d.Settings)
			for _, name := range names {
				if _, has := settings[name]; has {
					delete(settings, name)
					left[d.MAC] = append(left[d.MAC], name)
				}
			}
			if len(settings) < len(d.Settings) {
				devices[i].Settings = settings
				again = append(again, devices[i])
			}
		}
		if len(again) == 0 {
			continue
		}
		next, nextWarning, err := post(again)
		if err != nil {
			// The earlier answer stands for the other phones of the batch.
			for _, d := range again {
				r := &results[position[d.MAC]]
				if !refusal(err) {
					r.Result = resultUnknown
				}
				r.Reason += fmt.Sprintf(" (sent again without %s: %v)", strings.Join(left[d.MAC], ", "), err)
			}
			return results, warning, listAnswer, nil
		}
		for _, r := range next {
			mac := strings.ToLower(strings.TrimSpace(r.MAC))
			at, ok := position[mac]
			if !ok || len(left[mac]) == 0 {
				continue
			}
			if r.Result == "created" || r.Result == "updated" {
				r.Warnings = append(r.Warnings, fmt.Sprintf("sent without %s, which this VoiceML Apps does not accept: run devices again after its update", strings.Join(left[mac], ", ")))
			}
			results[at] = r
		}
		if warning == "" {
			warning = nextWarning
		}
	}
	return results, warning, listAnswer, nil
}
