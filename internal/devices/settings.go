package devices

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"fusionpbx-migration/internal/model"
)

// serverOwnedSettings are names the target would accept but that must not
// come from the source: they describe the old server (a phone would register
// there, or fetch its configuration there), belong to the line instead of
// the device, or configure FusionPBX's own provisioning endpoint.
var serverOwnedSettings = func() map[string]bool {
	out := map[string]bool{}
	for _, name := range []string{
		"server_address", "server_address_primary", "server_address_secondary",
		"outbound_proxy", "outbound_proxy_primary", "outbound_proxy_secondary",
		"sip_transport", "sip_port", "register_expires", "shared_line",
		"line_label", "line_display_name", "line_sip_port", "line_sip_transport", "line_register_expires",
		"user_id", "auth_id", "password", "display_name",
		"http_auth_enabled", "http_auth_type", "http_auth_username", "http_auth_password", "password_http_auth_length",
		"enabled", "auto_insert_enabled", "cidr", "path", "project_path", "template", "template_dir", "template_engine",
		"domain_name", "time", "microtime", "daylight_savings_auto", "vt_config_server_path",
		"contact_extensions", "contact_groups", "contact_permissions", "contact_users",
	} {
		out[name] = true
	}
	return out
}()

// settingPrefixes maps the prefix of a vendor setting to the template
// vendors that read it.
var settingPrefixes = map[string][]string{
	"aastra": {"aastra", "mitel"}, "mitel": {"mitel", "aastra"}, "algo": {"algo"}, "avaya": {"avaya"},
	"cisco": {"cisco", "linksys"}, "spa": {"cisco", "linksys"}, "digium": {"digium"}, "escene": {"escene"},
	"fanvil": {"fanvil"}, "flyingvoice": {"flyingvoice"}, "grandstream": {"grandstream"}, "gs": {"grandstream"},
	"htek": {"htek"}, "poly": {"poly", "polycom"}, "polycom": {"poly", "polycom"}, "sangoma": {"sangoma"},
	"snom": {"snom"}, "swissvoice": {"swissvoice"}, "telekonnectors": {"telekonnectors"}, "vtech": {"vtech"},
	"yealink": {"yealink"}, "yeastar": {"yeastar"}, "zoiper": {"zoiper"},
}

// forVendor reports whether a setting concerns a phone of the vendor.
func forVendor(name, vendor string) bool {
	prefix, _, _ := strings.Cut(name, "_")
	vendors, known := settingPrefixes[prefix]
	return !known || slices.Contains(vendors, vendor)
}

// inheritedSettings collects the enabled settings of category "provision",
// by domain: the installation's defaults, overridden by the domain's own.
func inheritedSettings(cfg *model.Config) map[string]map[string]string {
	defaults := map[string]string{}
	own := make(map[string]map[string]string, len(cfg.Domains))
	for _, d := range cfg.Domains {
		own[d.UUID] = map[string]string{}
		for key, value := range d.Settings {
			target := own[d.UUID]
			if k, ok := strings.CutPrefix(key, "global."); ok {
				key, target = k, defaults
			}
			// category/subcategory/type; an array is a list of rows of which
			// the IR holds one, and no template takes one.
			parts := strings.Split(key, "/")
			if len(parts) == 3 && parts[0] == "provision" && parts[2] != "array" {
				target[parts[1]] = value
			}
		}
	}
	for _, settings := range own {
		for name, value := range defaults {
			if _, set := settings[name]; !set {
				settings[name] = value
			}
		}
	}
	return own
}

// inheritedFor returns the domain's provisioning settings that concern a
// phone of the template's vendor and that the target takes.
func (t *translator) inheritedFor(d model.Device, mac, templateID string) map[string]string {
	vendor, _, _ := strings.Cut(templateID, "/")
	out := map[string]string{}
	var refused []string
	if zone, unknown := t.unknownZones[d.DomainUUID]; unknown {
		t.note(d, mac, "setting", "clock_zone_unknown", zone, LevelWarning,
			fmt.Sprintf("the domain's time zone %q is not known; the phone's clock settings were not worked out from it", zone))
	}
	for name, value := range t.inherited[d.DomainUUID] {
		switch {
		case serverOwnedSettings[name] || !forVendor(name, vendor):
		case checkSettingValue(name, value, t.cat) != "":
			refused = append(refused, name)
		default:
			out[name] = value
		}
	}
	if len(refused) > 0 {
		slices.Sort(refused)
		t.note(d, mac, "setting", "inherited_settings_dropped", "", LevelInfo,
			fmt.Sprintf("the domain's provisioning settings %s have no counterpart on the target", strings.Join(refused, ", ")))
	}
	return out
}

// labelText fills in the placeholders that FusionPBX's provision.php
// replaces in a key's label from the extension the key points at. VoiceML's
// renderer does not know ${caller_id_name} and ${user}, and takes
// ${extension} from the key's line instead.
func (t *translator) labelText(d model.Device, k model.DeviceKey) string {
	if !strings.Contains(k.Label, "${") {
		return k.Label
	}
	number := strings.TrimSpace(k.Value)
	if k.Type == "disabled" { // Cisco SPA: …;sub=1001@$PROXY;…
		number = ""
		for _, part := range strings.Split(k.Value, ";") {
			if sub, ok := strings.CutPrefix(part, "sub="); ok {
				number, _, _ = strings.Cut(sub, "@")
			}
		}
	}
	name := ""
	if strings.Trim(number, "0123456789") != "" {
		number = ""
	} else if x, ok := t.exts[t.extNums[d.DomainUUID+"\x00"+number]]; ok {
		name = x.EffectiveCIDName
	}
	return strings.NewReplacer("${caller_id_name}", name, "${extension}", number, "${user}", number).Replace(k.Label)
}

// polycomLineKeys gives a line the number of keys it occupies, which
// FusionPBX takes from the value of the line's "line" key on Polycom phones.
func (t *translator) polycomLineKeys(d model.Device, mac string, keys map[string][]Key, lines []AdditionalLine) {
	for _, list := range keys {
		for _, k := range list {
			if k.Vendor != "polycom" || k.Type != "line" || k.Value == "" {
				continue
			}
			if i := slices.IndexFunc(lines, func(l AdditionalLine) bool { return strconv.Itoa(l.Number) == k.Line }); i >= 0 {
				lines[i].LineKeys = k.Value
			} else if k.Line == "1" && k.Value != "1" {
				t.note(d, mac, "line", "line1_override", "line_keys", LevelWarning,
					fmt.Sprintf("line 1 occupies %s keys on the source; VoiceML has no such setting for line 1", k.Value))
			}
		}
	}
}
