package report

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"fusionpbx-migration/internal/model"
	"fusionpbx-migration/internal/runtime"
)

// emergencyCalls names what must be settled before a phone may have to call
// for help over VoiceML.
func (b *builder) emergencyCalls() {
	if !slices.ContainsFunc(b.cfg.Extensions, func(x model.Extension) bool { return x.Enabled && !x.Virtual }) {
		return
	}
	without, foreign := b.callerIDs(runtime.EmergencyCallerID)
	const feature = "emergency_calls"
	b.add(feature, "", StatusManualFollowUp,
		"register an emergency address with VoiceML for every number that phones present when they call 911, then check each by dialing 922 or 933, which reads the address back; do not test with 911. An address registered with the present carrier does not move along")
	if !routesEmergency(b.cfg.Dialplans) {
		b.add(feature, "", StatusManualFollowUp, "no enabled dialplan sends 911 to a gateway: add an outbound route for it, or phones cannot call for help")
	}
	if len(without) > 0 {
		b.add(feature, "", StatusManualFollowUp,
			fmt.Sprintf("VoiceML refuses 911 calls from %d extension(s) with neither an emergency nor an outbound caller ID number; give each a number of the account: %s", len(without), strings.Join(without, ", ")))
	}
	if len(foreign) > 0 {
		b.add(feature, "", StatusManualFollowUp,
			fmt.Sprintf("%d extension(s) present a number on 911 calls that map did not route (it only checks DIDs named by --assign-phone/--assign-destinations); confirm the number is owned or verified on the VoiceML account, otherwise the calls are refused: %s", len(foreign), strings.Join(foreign, ", ")))
	}
}

// outsideCalls names the extensions whose calls to numbers VoiceML refuses.
func (b *builder) outsideCalls() {
	without, foreign := b.callerIDs(runtime.OutboundCallerID)
	if len(without) > 0 {
		b.add("caller_ids", "", StatusManualFollowUp,
			fmt.Sprintf("%d extension(s) have no outbound caller ID number, and the site no default: VoiceML refuses their outside calls unless the dialplan sets one: %s", len(without), strings.Join(without, ", ")))
	}
	if len(foreign) > 0 {
		b.add("caller_ids", "", StatusManualFollowUp,
			fmt.Sprintf("%d extension(s) have an outbound caller ID number that map did not route (it only checks DIDs named by --assign-phone/--assign-destinations); confirm the number is owned or verified on the VoiceML account, otherwise their outside calls are refused: %s", len(foreign), strings.Join(foreign, ", ")))
	}
}

// callerIDs lists the enabled extensions without a number to present, and,
// once map ran, those with one the account does not own.
func (b *builder) callerIDs(number func(*model.Config, *model.Extension) string) (without, foreign []string) {
	for i := range b.cfg.Extensions {
		x := &b.cfg.Extensions[i]
		if !x.Enabled || x.Virtual {
			continue
		}
		switch n := number(b.cfg, x); {
		case n == "":
			without = append(without, x.Extension)
		case b.executed && b.cfg.Provisioned.PhoneNumbers[n] == "":
			foreign = append(foreign, x.Extension)
		}
	}
	return without, foreign
}

// routesEmergency reports an enabled dialplan for 911 that bridges to a
// gateway. Only enabled condition/action details in the same condition group
// can form such a route.
func routesEmergency(dialplans []model.Dialplan) bool {
	for _, dp := range dialplans {
		if !dp.Enabled {
			continue
		}
		matches, bridges := map[int]bool{}, map[int]bool{}
		for _, d := range dp.Details {
			if !d.Enabled {
				continue
			}
			group := 0
			if n, err := strconv.Atoi(strings.TrimSpace(d.Group)); err == nil {
				group = n
			}
			switch {
			case d.Tag == "condition" && d.Type == "destination_number":
				re, err := model.CompileExpression(d.Data)
				if err == nil && d.Data != "" && re.MatchString("911") {
					matches[group] = true
				}
			case d.Tag == "action" && d.Type == "bridge" && strings.Contains(d.Data, "sofia/"):
				bridges[group] = true
			}
		}
		for group := range matches {
			if bridges[group] {
				return true
			}
		}
	}
	return false
}
