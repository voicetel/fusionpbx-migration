package runtime

import (
	"slices"
	"strings"

	"fusionpbx-migration/internal/model"
)

// actCallBlock is app/call_block/index.lua, which the call_block dialplan
// runs for inbound and outbound calls. The rules are looked at once per call.
func (e *exec) actCallBlock() {
	if _, done := e.vars.Get("call_block"); done {
		return
	}
	cb := e.callBlockRule()
	if cb == nil {
		return
	}
	e.vars.Set("call_block", "true")
	e.vars.Set("call_block_uuid", cb.UUID)
	e.vars.Set("call_block_app", cb.BlockType)
	e.note("call block rule %q applies: %s %s", cb.Name+" "+cb.Number, cb.BlockType, cb.Action)
	switch cb.BlockType {
	case "busy":
		e.actRespond("486")
	case "reject":
		e.actRespond("600")
	case "hold":
		e.note("call block: hold is not played its music; the call is rejected")
		e.actRespond("600")
	case "extension", "ivr", "ring_group", "voicemail":
		if cb.Action == "" {
			return
		}
		to := cb.Action
		if cb.BlockType == "voicemail" {
			to = "*99" + to
		}
		e.actTransfer(to + " XML " + e.call.Context)
	}
}

// callBlockRule returns the rule for this call, the last of several as in
// the script's loop over the rows.
func (e *exec) callBlockRule() *model.CallBlock {
	direction, _ := e.vars.Get("call_direction")
	name, _ := e.vars.Get("caller_id_name")
	extension, _ := e.vars.Get("extension_uuid")
	var numbers []string
	switch direction {
	case "inbound":
		number, _ := e.vars.Get("caller_id_number")
		numbers = []string{number}
		// The platform gives +1 numbers in full. The carrier may have sent
		// ten digits before, which is how the rules are then written.
		if ten, ok := strings.CutPrefix(strings.TrimPrefix(number, "+"), "1"); ok && len(ten) == 10 {
			numbers = append(numbers, ten)
		}
	case "outbound":
		numbers = []string{e.call.DestinationNumber}
	default:
		return nil
	}
	for _, cb := range slices.Backward(e.sn.cfg.CallBlocks) {
		ruleDirection := cb.Direction
		if ruleDirection == "" { // before FusionPBX had the column
			ruleDirection = "inbound"
		}
		if cb.Enabled && ruleDirection == direction &&
			(cb.DomainUUID == "" || cb.DomainUUID == e.call.DomainUUID) &&
			(cb.ExtensionUUID == "" || cb.ExtensionUUID == extension) &&
			slices.ContainsFunc(numbers, func(n string) bool { return callBlockMatches(&cb, name, n) }) {
			return &cb
		}
	}
	return nil
}

// callBlockMatches compares name and number as the script's query does. A
// rule without a name also matches the numbers that start with its number.
func callBlockMatches(cb *model.CallBlock, name, number string) bool {
	if cb.Number == "" {
		return cb.Name != "" && cb.Name == name
	}
	if cb.Name != "" && cb.Name != name {
		return false
	}
	for _, n := range []string{"+" + cb.CountryCode + cb.Number, cb.CountryCode + cb.Number, cb.Number} {
		if number == n || cb.Name == "" && strings.HasPrefix(number, n) {
			return true
		}
	}
	return false
}
