package devices

import (
	"strconv"
	"time"
	_ "time/tzdata" // zones the host lacks: Debian 13 has no US/Eastern

	"fusionpbx-migration/internal/model"
)

// domainZones returns the setting domain > time_zone by domain, the
// installation's default where the domain has none. Its type is "text" since
// June 2026 and was "name" before.
func domainZones(cfg *model.Config) map[string]string {
	def := ""
	out := make(map[string]string, len(cfg.Domains))
	for _, d := range cfg.Domains {
		for _, key := range []string{"domain/time_zone/name", "domain/time_zone/text"} {
			if v := d.Settings["global."+key]; v != "" {
				def = v
			}
			if v := d.Settings[key]; v != "" {
				out[d.UUID] = v
			}
		}
	}
	for _, d := range cfg.Domains {
		if out[d.UUID] == "" {
			out[d.UUID] = def
		}
	}
	return out
}

// clockSettings works out what FusionPBX's provision.php sets for a phone's
// clock when provision > daylight_savings_auto is on: the standard offset
// and, where the zone has daylight saving, its start and end in the year of
// now. FusionPBX does it whenever a phone fetches its file, over the values of
// the domain, the profile and the device. An unknown zone gives nil.
//
// The lower of the January and July offsets is the standard one. That also
// holds for Ireland, whose zone data calls winter the daylight saving time. For
// the southern hemisphere FusionPBX has January 1 as the start; this has the
// real one.
func clockSettings(zone string, now time.Time) map[string]string {
	if zone == "" {
		zone = "UTC"
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return nil
	}
	year := now.In(loc).Year()
	offset := func(at time.Time) int { _, o := at.Zone(); return o }
	january := time.Date(year, time.January, 1, 0, 0, 0, 0, loc)
	july := time.Date(year, time.July, 1, 0, 0, 0, 0, loc)
	standard := min(offset(january), offset(july))
	out := map[string]string{"polycom_gmt_offset": strconv.Itoa(standard)}
	if offset(january) == offset(july) {
		return out
	}
	for at := january; ; {
		_, next := at.ZoneBounds()
		if next.IsZero() || next.Year() != year {
			return out
		}
		// ZoneBounds also ends a zone at the turn of a year (US/Eastern).
		if offset(next) == offset(at) {
			at = next
			continue
		}
		name := "daylight_savings_stop_"
		if offset(next) > standard {
			name = "daylight_savings_start_"
		}
		out[name+"month"], out[name+"day"], out[name+"time"] = next.Format("01"), next.Format("02"), next.Format("15")
		at = next
	}
}

// addClock puts the calculated clock settings into the domains' inherited
// ones. It returns those that neither a profile nor a device overrides, and
// the zones it does not know, by domain.
func addClock(cfg *model.Config, inherited map[string]map[string]string, now time.Time) (fixed map[string]map[string]string, unknown map[string]string) {
	fixed, unknown = map[string]map[string]string{}, map[string]string{}
	zones := domainZones(cfg)
	for uuid, settings := range inherited {
		// Installations from before FusionPBX 5.4 do not have the setting.
		if settings["daylight_savings_auto"] != "true" {
			continue
		}
		clock := clockSettings(zones[uuid], now)
		if clock == nil {
			unknown[uuid] = zones[uuid]
			continue
		}
		fixed[uuid] = clock
		for name, value := range clock {
			settings[name] = value
		}
		for name, prefix := range map[string]string{
			"yealink_time_zone_start_time": "daylight_savings_start_", "yealink_time_zone_end_time": "daylight_savings_stop_",
		} {
			if _, set := settings[name]; !set && clock[prefix+"month"] != "" {
				settings[name] = clock[prefix+"month"] + "/" + clock[prefix+"day"] + "/" + clock[prefix+"time"]
			}
		}
	}
	return fixed, unknown
}
