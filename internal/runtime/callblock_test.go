package runtime

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// callBlockConfig is FusionPBX's call_block dialplan before one that answers
// everything else.
func callBlockConfig(enabled bool, rules ...model.CallBlock) *model.Config {
	for i := range rules {
		rules[i].Enabled = true
	}
	dialplans := []model.Dialplan{{UUID: "in", DomainUUID: "d1", Name: "direction", Context: "public", Order: "30",
		Continue: true, Enabled: true, Details: []model.DialplanDetail{
			detail("0", "condition", "destination_number", "^.*$", ""), inbound(),
		}}}
	for _, context := range []string{"public", "pbx.example.com"} {
		dialplans = append(dialplans,
			model.Dialplan{UUID: "cb-" + context, DomainUUID: "d1", Name: "call_block", Context: context, Order: "40",
				Continue: true, Enabled: enabled, Details: []model.DialplanDetail{
					detail("0", "condition", "${call_direction}", "^(inbound|outbound)$", ""),
					detail("0", "action", "lua", "app.lua call_block", ""),
				}},
			model.Dialplan{UUID: "dp-" + context, DomainUUID: "d1", Name: "rest", Context: context, Order: "100",
				Enabled: true, Details: []model.DialplanDetail{
					detail("0", "condition", "destination_number", "^.*$", ""),
					detail("0", "action", "bridge", "user/1000@pbx.example.com", ""),
				}})
	}
	return &model.Config{
		Domains:    []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		CallBlocks: rules, Dialplans: dialplans,
	}
}

func TestCallBlock(t *testing.T) {
	const (
		busy     = `<Reject reason="busy"`
		passes   = `<Dial`
		transfer = `<Redirect>https://rt.example.com/domain/d1/voice?context=public&amp;transfer_to=`
	)
	rule := func(change func(*model.CallBlock)) model.CallBlock {
		cb := model.CallBlock{UUID: "cb", DomainUUID: "d1", Number: "15551234567", BlockType: "busy"}
		change(&cb)
		return cb
	}
	as := func(app, data string) model.CallBlock {
		return rule(func(cb *model.CallBlock) { cb.BlockType, cb.Action = app, data })
	}
	number := func(cc, n string) model.CallBlock {
		return rule(func(cb *model.CallBlock) { cb.CountryCode, cb.Number = cc, n })
	}
	for name, tc := range map[string]struct {
		rules []model.CallBlock
		want  string
	}{
		"number":               {[]model.CallBlock{number("", "15551234567")}, busy},
		"without the 1":        {[]model.CallBlock{number("", "5551234567")}, busy},
		"country code":         {[]model.CallBlock{number("1", "5551234567")}, busy},
		"beginning":            {[]model.CallBlock{number("", "1555")}, busy},
		"another number":       {[]model.CallBlock{number("", "15559")}, passes},
		"every domain":         {[]model.CallBlock{rule(func(cb *model.CallBlock) { cb.DomainUUID = "" })}, busy},
		"another domain":       {[]model.CallBlock{rule(func(cb *model.CallBlock) { cb.DomainUUID = "d2" })}, passes},
		"an extension's":       {[]model.CallBlock{rule(func(cb *model.CallBlock) { cb.ExtensionUUID = "e1" })}, passes},
		"outbound":             {[]model.CallBlock{rule(func(cb *model.CallBlock) { cb.Direction = "outbound" })}, passes},
		"name only":            {[]model.CallBlock{rule(func(cb *model.CallBlock) { cb.Name, cb.Number = "Alice", "" })}, busy},
		"another name":         {[]model.CallBlock{rule(func(cb *model.CallBlock) { cb.Name = "Bob" })}, passes},
		"name, whole number":   {[]model.CallBlock{rule(func(cb *model.CallBlock) { cb.Name = "Alice" })}, busy},
		"name, part of number": {[]model.CallBlock{rule(func(cb *model.CallBlock) { cb.Name, cb.Number = "Alice", "1555" })}, passes},
		"empty rule":           {[]model.CallBlock{number("", "")}, passes},
		"reject":               {[]model.CallBlock{as("reject", "")}, busy},
		"extension":            {[]model.CallBlock{as("extension", "1001")}, transfer + "1001<"},
		"voicemail":            {[]model.CallBlock{as("voicemail", "1001")}, transfer + "%2A991001<"},
		"last rule wins":       {[]model.CallBlock{as("busy", ""), as("ivr", "5000")}, transfer + "5000<"},
	} {
		in := interp(callBlockConfig(true, tc.rules...))
		in.BaseURL = "https://rt.example.com"
		if got := string(in.RunVoice(call(), "")); !strings.Contains(got, tc.want) {
			t.Errorf("%s: want %s in %s", name, tc.want, got)
		}
	}

	in := interp(callBlockConfig(false, as("busy", "")))
	if got := string(in.RunVoice(call(), "")); !strings.Contains(got, passes) {
		t.Errorf("disabled call_block dialplan: %s", got)
	}
}

// A blocked caller sent elsewhere is not blocked again there.
func TestCallBlockTransfersOnce(t *testing.T) {
	in := interp(callBlockConfig(true, model.CallBlock{UUID: "cb", Number: "15551234567", BlockType: "extension", Action: "1001"}))
	in.BaseURL = "https://rt.example.com"
	if got := string(in.RunVoice(call(), "")); !strings.Contains(got, "transfer_to=1001") {
		t.Fatalf("not transferred: %s", got)
	}
	if got := string(in.RunVoice(call(), "1001")); !strings.Contains(got, "<Dial") {
		t.Errorf("after the transfer: %s", got)
	}
}

func TestCallBlockOutbound(t *testing.T) {
	cfg := callBlockConfig(true, model.CallBlock{UUID: "cb", DomainUUID: "d1", ExtensionUUID: "e1", Direction: "outbound",
		Number: "900", BlockType: "reject"})
	for i := range cfg.Dialplans {
		if cfg.Dialplans[i].Name == "call_block" {
			cfg.Dialplans[i].Details = append([]model.DialplanDetail{
				{Group: "0", Tag: "condition", Type: "destination_number", Data: "^.*$", BreakOn: "never", Enabled: true},
				{Group: "0", Tag: "action", Type: "set", Data: "call_direction=outbound", Inline: true, Enabled: true},
			}, cfg.Dialplans[i].Details...)
			for j := 2; j < len(cfg.Dialplans[i].Details); j++ {
				cfg.Dialplans[i].Details[j].Group = "1"
			}
		}
	}
	for _, tc := range []struct{ extension, number, want string }{
		{"e1", "9005551212", "<Reject"},
		{"e2", "9005551212", "<Dial"},
		{"e1", "8005551212", "<Dial"},
	} {
		c := call()
		c.Context, c.DestinationNumber = "pbx.example.com", tc.number
		c.Caller = &model.Extension{UUID: tc.extension, DomainUUID: "d1", Extension: "1000"}
		if got := string(interp(cfg).RunVoice(c, "")); !strings.Contains(got, tc.want) {
			t.Errorf("%s calls %s: want %s in %s", tc.extension, tc.number, tc.want, got)
		}
	}
}

func TestRunsCallBlock(t *testing.T) {
	if !RunsCallBlock(callBlockConfig(true).Dialplans) || RunsCallBlock(callBlockConfig(false).Dialplans) {
		t.Error("RunsCallBlock does not follow the dialplan's enabled flag")
	}
}
