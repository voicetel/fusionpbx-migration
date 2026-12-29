package model

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// SelectDomains returns the part of cfg that concerns the named FusionPBX
// domains, for an installation whose domains go to different VoiceML
// accounts. What belongs to no domain (global dialplans, access controls,
// shared gateways) stays, and so does what something selected uses of another
// domain: a gateway it dials, the profile of a phone. cfg is not changed.
func SelectDomains(cfg *Config, names []string) (*Config, error) {
	selected := map[string]bool{"": true} // by uuid; "" = global
	for _, name := range names {
		i := slices.IndexFunc(cfg.Domains, func(d Domain) bool { return strings.EqualFold(d.Name, name) })
		if i < 0 {
			return nil, fmt.Errorf("no domain %q in the source", name)
		}
		selected[cfg.Domains[i].UUID] = true
	}
	if len(selected) == 1 {
		return nil, fmt.Errorf("no domain selected")
	}
	s := selection{domains: selected, dropped: map[string]bool{}}

	out := *cfg
	out.Domains = pick(s, cfg.Domains, func(d Domain) (string, string) { return d.UUID, d.UUID })
	// Default settings ride on the first domain (see builder.domains).
	if first := &out.Domains[0]; first.UUID != cfg.Domains[0].UUID {
		first.Settings = maps.Clone(first.Settings)
		if first.Settings == nil {
			first.Settings = map[string]string{}
		}
		for k, v := range cfg.Domains[0].Settings {
			if strings.HasPrefix(k, "global.") {
				first.Settings[k] = v
			}
		}
	}
	out.Extensions = pick(s, cfg.Extensions, func(x Extension) (string, string) { return x.DomainUUID, x.UUID })
	out.Devices = pick(s, cfg.Devices, func(x Device) (string, string) { return x.DomainUUID, x.UUID })
	out.DeviceProfiles = pick(s, cfg.DeviceProfiles, func(x DeviceProfile) (string, string) { return x.DomainUUID, x.UUID }, func(x *DeviceProfile) bool {
		return x.UUID != "" && slices.ContainsFunc(out.Devices, func(d Device) bool { return d.ProfileUUID == x.UUID })
	})
	out.Destinations = pick(s, cfg.Destinations, func(x Destination) (string, string) { return x.DomainUUID, x.UUID })
	out.Dialplans = pick(s, cfg.Dialplans, func(x Dialplan) (string, string) { return x.DomainUUID, x.UUID })
	out.IVRMenus = pick(s, cfg.IVRMenus, func(x IVRMenu) (string, string) { return x.DomainUUID, x.UUID })
	out.RingGroups = pick(s, cfg.RingGroups, func(x RingGroup) (string, string) { return x.DomainUUID, x.UUID })
	out.CallFlows = pick(s, cfg.CallFlows, func(x CallFlow) (string, string) { return x.DomainUUID, x.UUID })
	out.TimeConds = pick(s, cfg.TimeConds, func(x TimeCondition) (string, string) { return x.DomainUUID, x.UUID })
	out.Queues = pick(s, cfg.Queues, func(x Queue) (string, string) { return x.DomainUUID, x.UUID })
	out.Conferences = pick(s, cfg.Conferences, func(x Conference) (string, string) { return x.DomainUUID, x.UUID })
	out.Voicemails = pick(s, cfg.Voicemails, func(x Voicemail) (string, string) { return x.DomainUUID, x.UUID })
	out.VoicemailGreetings = pick(s, cfg.VoicemailGreetings, func(x VoicemailGreeting) (string, string) { return x.DomainUUID, x.UUID })
	out.Phrases = pick(s, cfg.Phrases, func(x Phrase) (string, string) { return x.DomainUUID, x.UUID })
	out.Recordings = pick(s, cfg.Recordings, func(x Recording) (string, string) { return x.DomainUUID, x.UUID })
	out.FollowMes = pick(s, cfg.FollowMes, func(x FollowMe) (string, string) { return x.DomainUUID, x.UUID })
	out.CallBlocks = pick(s, cfg.CallBlocks, func(x CallBlock) (string, string) { return x.DomainUUID, x.UUID })
	out.MusicOnHold = pick(s, cfg.MusicOnHold, func(x MusicOnHold) (string, string) { return x.DomainUUID, x.UUID })
	out.PINNumbers = pick(s, cfg.PINNumbers, func(x PINNumber) (string, string) { return x.DomainUUID, x.UUID })
	out.Unmapped = pick(s, cfg.Unmapped, func(x UnmappedRow) (string, string) { return x.Fields["domain_uuid"], x.UUID })
	var err error
	if out.Gateways, err = s.gateways(out, cfg.Gateways); err != nil {
		return nil, err
	}
	out.Warnings = slices.DeleteFunc(slices.Clone(cfg.Warnings), func(w Warning) bool { return w.ObjectID != "" && s.dropped[w.ObjectID] })
	return &out, nil
}

type selection struct {
	domains map[string]bool
	dropped map[string]bool // uuids of what was left out
}

// gateways keeps the gateways of the selected domains and those of others that
// out names: an outbound route can use any domain's gateway, by its uuid
// (permission outbound_route_any_gateway). No later step needs the password of
// such a gateway, so the other customer's stays out.
func (s selection) gateways(out Config, all []Gateway) ([]Gateway, error) {
	out.Gateways, out.Unmapped, out.Warnings = nil, nil, nil // not places that dial
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("find the gateways in use: %w", err)
	}
	inUse := strings.ToLower(string(raw))
	return pick(s, all, func(x Gateway) (string, string) { return x.DomainUUID, x.UUID }, func(x *Gateway) bool {
		x.Password = ""
		return x.UUID != "" && strings.Contains(inUse, strings.ToLower(x.UUID))
	}), nil
}

// pick keeps the items of the selected domains; key returns an item's domain
// and its own uuid. An item of another domain stays when one of also says so.
func pick[T any](s selection, in []T, key func(T) (domain, uuid string), also ...func(*T) bool) []T {
	if in == nil {
		return nil
	}
	out := make([]T, 0, len(in))
	for _, x := range in {
		domain, uuid := key(x)
		if s.domains[domain] || slices.ContainsFunc(also, func(f func(*T) bool) bool { return f(&x) }) {
			out = append(out, x)
		} else {
			s.dropped[uuid] = true
		}
	}
	return out
}
