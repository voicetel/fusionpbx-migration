package model

import (
	"encoding/json"
	"fmt"
	"strings"
)

// firstValue returns the first non-empty column value. FusionPBX renamed
// several device columns during the supported schema range, so builders use
// the current name first and the deprecated name as a fallback.
func firstValue(row map[string]string, keys ...string) string {
	for _, key := range keys {
		if value := s(row, key); value != "" {
			return value
		}
	}
	return ""
}

// deviceBool reads the boolean text used by the device tables. The device
// schema has used true/false and 1/0 over the supported range, and Postgres
// boolean columns reach the model as t/f when pg_dump omits CREATE TABLE
// (a data-only dump) or declares them as text, as in flag (#51). An absent,
// empty or unrecognized column uses def.
func deviceBool(row map[string]string, def bool, keys ...string) bool {
	value := strings.ToLower(firstValue(row, keys...))
	if value == "" {
		return def
	}
	switch value {
	case "true", "t", "1", "yes", "on":
		return true
	case "false", "f", "0", "no", "off":
		return false
	default:
		return def
	}
}

// SharedLine is v_device_lines.shared_line as it is typed into FusionPBX and
// printed by the phone's template: "shared" for Polycom and Cisco, "on" for
// Snom, a number for Yealink. "" is a line that is not shared.
type SharedLine string

// UnmarshalJSON also reads the true and false that v0.4.6 and
// earlier wrote, where true was sent as "shared".
func (l *SharedLine) UnmarshalJSON(b []byte) error {
	switch string(b) {
	case "true":
		*l = "shared"
		return nil
	case "false":
		*l = ""
		return nil
	}
	return json.Unmarshal(b, (*string)(l))
}

// deviceInventory builds profiles first, then devices and their child rows.
// Child rows are attached by UUID rather than by map iteration so the IR is
// deterministic for a given snapshot.
func (b *builder) deviceInventory() {
	profiles := map[string]int{}
	for _, row := range b.rows("v_device_profiles") {
		uuid := s(row, "device_profile_uuid")
		if uuid == "" {
			b.unmapped("v_device_profiles", "", "missing device_profile_uuid", row)
			continue
		}
		profiles[uuid] = len(b.cfg.DeviceProfiles)
		b.cfg.DeviceProfiles = append(b.cfg.DeviceProfiles, DeviceProfile{
			UUID:        uuid,
			DomainUUID:  s(row, "domain_uuid"),
			Name:        s(row, "device_profile_name"),
			Description: s(row, "device_profile_description"),
			Enabled:     deviceBool(row, true, "device_profile_enabled"),
		})
	}

	for _, row := range b.rows("v_device_profile_keys") {
		profileUUID := s(row, "device_profile_uuid")
		index, ok := profiles[profileUUID]
		if !ok {
			b.unmapped("v_device_profile_keys", firstValue(row, "device_profile_key_uuid"), "profile not modeled", row)
			continue
		}
		b.cfg.DeviceProfiles[index].Keys = append(b.cfg.DeviceProfiles[index].Keys,
			deviceKeyFromRow(row, "device_profile_key_uuid", "profile_key"))
	}
	for _, row := range b.rows("v_device_profile_settings") {
		profileUUID := s(row, "device_profile_uuid")
		index, ok := profiles[profileUUID]
		if !ok {
			b.unmapped("v_device_profile_settings", firstValue(row, "device_profile_setting_uuid"), "profile not modeled", row)
			continue
		}
		b.cfg.DeviceProfiles[index].Settings = append(b.cfg.DeviceProfiles[index].Settings,
			deviceSettingFromRow(row, "device_profile_setting_uuid", "profile_setting"))
	}

	devices := map[string]int{}
	for _, row := range b.rows("v_devices") {
		uuid := firstValue(row, "device_uuid", "hardware_device_uuid")
		if uuid == "" {
			b.unmapped("v_devices", "", "missing device_uuid", row)
			continue
		}
		devices[uuid] = len(b.cfg.Devices)
		b.cfg.Devices = append(b.cfg.Devices, Device{
			UUID:          uuid,
			MAC:           firstValue(row, "device_address", "device_mac_address"),
			Template:      firstValue(row, "device_template", "phone_template"),
			Vendor:        firstValue(row, "device_vendor", "phone_vendor"),
			Label:         firstValue(row, "device_label", "phone_label"),
			Description:   firstValue(row, "device_description", "phone_description"),
			Location:      s(row, "device_location"),
			Firmware:      firstValue(row, "device_firmware_version", "phone_firmware_version"),
			Enabled:       deviceBool(row, true, "device_enabled", "device_provision_enable"),
			ProfileUUID:   s(row, "device_profile_uuid"),
			AlternateUUID: s(row, "device_uuid_alternate"),
			DomainUUID:    s(row, "domain_uuid"),
			UserUUID:      firstValue(row, "device_user_uuid", "user_uuid"),
			Username:      s(row, "device_username"),
			Password:      s(row, "device_password"),
		})
	}

	for _, row := range b.rows("v_device_lines") {
		deviceUUID := s(row, "device_uuid")
		index, ok := devices[deviceUUID]
		if !ok {
			b.unmapped("v_device_lines", s(row, "device_line_uuid"), "device not modeled", row)
			continue
		}
		b.cfg.Devices[index].Lines = append(b.cfg.Devices[index].Lines, DeviceLine{
			UUID:                   s(row, "device_line_uuid"),
			LineNumber:             s(row, "line_number"),
			ServerAddress:          s(row, "server_address"),
			ServerAddressPrimary:   s(row, "server_address_primary"),
			ServerAddressSecondary: s(row, "server_address_secondary"),
			OutboundProxyPrimary:   firstValue(row, "outbound_proxy_primary", "outbound_proxy"),
			OutboundProxySecondary: s(row, "outbound_proxy_secondary"),
			Label:                  s(row, "label"),
			DisplayName:            s(row, "display_name"),
			UserID:                 firstValue(row, "user_id", "user_uuid"),
			AuthID:                 s(row, "auth_id"),
			Password:               s(row, "password"),
			SIPPort:                s(row, "sip_port"),
			SIPTransport:           s(row, "sip_transport"),
			RegisterExpires:        s(row, "register_expires"),
			SharedLine:             SharedLine(s(row, "shared_line")),
			Enabled:                deviceBool(row, true, "enabled"),
		})
	}

	// Some schemas still carry device_profile_uuid on device key/setting
	// rows. Prefer the device parent when present, otherwise use the profile
	// parent instead of dropping the row.
	for _, row := range b.rows("v_device_keys") {
		if deviceUUID := s(row, "device_uuid"); deviceUUID != "" {
			index, ok := devices[deviceUUID]
			if !ok {
				b.unmapped("v_device_keys", s(row, "device_key_uuid"), "device not modeled", row)
				continue
			}
			b.cfg.Devices[index].Keys = append(b.cfg.Devices[index].Keys,
				deviceKeyFromRow(row, "device_key_uuid", "device_key"))
			continue
		}
		if profileUUID := s(row, "device_profile_uuid"); profileUUID != "" {
			index, ok := profiles[profileUUID]
			if !ok {
				b.unmapped("v_device_keys", s(row, "device_key_uuid"), "profile not modeled", row)
				continue
			}
			b.cfg.DeviceProfiles[index].Keys = append(b.cfg.DeviceProfiles[index].Keys,
				deviceKeyFromRow(row, "device_key_uuid", "device_key"))
			continue
		}
		b.unmapped("v_device_keys", s(row, "device_key_uuid"), "missing device or profile uuid", row)
	}
	for _, row := range b.rows("v_device_settings") {
		if deviceUUID := s(row, "device_uuid"); deviceUUID != "" {
			index, ok := devices[deviceUUID]
			if !ok {
				b.unmapped("v_device_settings", s(row, "device_setting_uuid"), "device not modeled", row)
				continue
			}
			b.cfg.Devices[index].Settings = append(b.cfg.Devices[index].Settings,
				deviceSettingFromRow(row, "device_setting_uuid", "device_setting"))
			continue
		}
		if profileUUID := s(row, "device_profile_uuid"); profileUUID != "" {
			index, ok := profiles[profileUUID]
			if !ok {
				b.unmapped("v_device_settings", s(row, "device_setting_uuid"), "profile not modeled", row)
				continue
			}
			b.cfg.DeviceProfiles[index].Settings = append(b.cfg.DeviceProfiles[index].Settings,
				deviceSettingFromRow(row, "device_setting_uuid", "device_setting"))
			continue
		}
		b.unmapped("v_device_settings", s(row, "device_setting_uuid"), "missing device or profile uuid", row)
	}

	b.resolveDeviceLines()
}

func deviceKeyFromRow(row map[string]string, uuidKey, prefix string) DeviceKey {
	return DeviceKey{
		UUID:      s(row, uuidKey),
		ID:        s(row, prefix+"_id"),
		Category:  s(row, prefix+"_category"),
		Vendor:    s(row, prefix+"_vendor"),
		Type:      s(row, prefix+"_type"),
		Subtype:   s(row, prefix+"_subtype"),
		Line:      s(row, prefix+"_line"),
		Value:     s(row, prefix+"_value"),
		Extension: s(row, prefix+"_extension"),
		Protected: deviceBool(row, false, prefix+"_protected"),
		Label:     s(row, prefix+"_label"),
		Icon:      s(row, prefix+"_icon"),
	}
}

func deviceSettingFromRow(row map[string]string, uuidKey, prefix string) DeviceSetting {
	return DeviceSetting{
		UUID:        s(row, uuidKey),
		Category:    s(row, prefix+"_category"),
		Subcategory: s(row, prefix+"_subcategory"),
		Name:        s(row, prefix+"_name"),
		Value:       s(row, prefix+"_value"),
		Enabled:     deviceBool(row, true, prefix+"_enabled"),
		Description: s(row, prefix+"_description"),
	}
}

// resolveDeviceLines links a line's user_id to the extension it registers as.
// FusionPBX installations contain both extension numbers and UUIDs in this
// field depending on version, so accept either within the line's domain, and the
// number alias, which directory.lua takes for the extension. The domain is the
// one server_address names, which can be another than the device's.
func (b *builder) resolveDeviceLines() {
	byDomainNumber := map[string]int{}
	byUUID := map[string]int{}
	numbers := map[string]bool{}
	for i, extension := range b.cfg.Extensions {
		byUUID[extension.UUID] = i
		byDomainNumber[extension.DomainUUID+"|"+extension.Extension] = i
		numbers[extension.Extension] = true
	}
	for i, extension := range b.cfg.Extensions {
		if key := extension.DomainUUID + "|" + extension.NumberAlias; extension.Enabled && extension.NumberAlias != "" {
			if _, taken := byDomainNumber[key]; !taken {
				byDomainNumber[key] = i
			}
		}
	}
	domains := map[string]string{}
	for _, d := range b.cfg.Domains {
		domains[strings.ToLower(d.Name)] = d.UUID
	}
	delete(domains, "")

	for i := range b.cfg.Devices {
		device := &b.cfg.Devices[i]
		for j := range device.Lines {
			line := &device.Lines[j]
			line.DomainUUID = domains[strings.ToLower(strings.TrimSpace(line.ServerAddress))]
			if line.UserID == "" {
				continue
			}
			domain := line.DomainUUID
			if domain == "" {
				domain = device.DomainUUID
			}
			index, ok := byDomainNumber[domain+"|"+line.UserID]
			if !ok {
				index, ok = byUUID[line.UserID]
				ok = ok && b.cfg.Extensions[index].DomainUUID == domain
			}
			if ok {
				line.ExtensionUUID = b.cfg.Extensions[index].UUID
				line.Extension = b.cfg.Extensions[index].Extension
				continue
			}

			_, otherDomain := byUUID[line.UserID]
			detail := "does not resolve to an extension in domain"
			if otherDomain || numbers[line.UserID] {
				detail = "resolves to an extension in another domain, not domain"
			}
			b.cfg.Warnings = append(b.cfg.Warnings, Warning{
				Feature:  "devices",
				ObjectID: device.UUID,
				Detail:   fmt.Sprintf("device line %s user_id %q %s %s", line.LineNumber, line.UserID, detail, domain),
			})
		}
	}
}
