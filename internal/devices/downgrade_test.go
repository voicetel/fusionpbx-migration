package devices

import (
	"slices"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

func dstSite() *model.Config {
	cfg := site(mac1, mac2)
	for i := range cfg.Devices {
		cfg.Devices[i].Settings = []model.DeviceSetting{{Subcategory: "admin_name", Value: "a", Enabled: true}}
	}
	cfg.Devices[0].Settings = append(cfg.Devices[0].Settings, model.DeviceSetting{Subcategory: "daylight_savings_stop_month", Value: "11", Enabled: true})
	return cfg
}

func TestImportWithoutTheEndOfDaylightSaving(t *testing.T) {
	imports := func(a *apps) int {
		n := 0
		for _, r := range a.requests {
			if r == "POST desk-phones/import" {
				n++
			}
		}
		return n
	}

	a, c := newApps(t)
	run(t, importer(c, mapped()), dstSite())
	if a.phones[mac1].Settings["daylight_savings_stop_month"] != "11" || imports(a) != 1 {
		t.Errorf("a current VoiceML Apps gets the name: %v, %d imports", a.phones[mac1].Settings, imports(a))
	}

	a, c = newApps(t)
	a.refuses = slices.Concat(recentSettings...)
	cfg, state := dstSite(), mapped()
	doc, err := Translate(cfg, Options{})
	if err != nil {
		t.Fatal(err)
	}
	res, err := importer(c, state).Run(cfg, doc)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(res, func(r Result) bool { return r.Subject == mac1 })
	if res[i].Status != "created" || !strings.Contains(res[i].Detail, "sent without daylight_savings_stop_month,") {
		t.Errorf("result = %+v", res[i])
	}
	got := a.phones[mac1].Settings
	if _, has := got["daylight_savings_stop_month"]; has || got["admin_name"] != "a" || imports(a) != 2 || len(state.Devices) != 2 {
		t.Errorf("settings %v, %d imports, ledger %v", got, imports(a), state.Devices)
	}

	// One that knows the daylight saving names, not the later ones, gets them.
	for _, tc := range []struct {
		refuses       []string
		imports, left int
	}{{recentSettings[0], 2, 2}, {slices.Concat(recentSettings...), 3, 1}, {nil, 1, 3}} {
		a, c = newApps(t)
		a.refuses = tc.refuses
		cfg := dstSite()
		cfg.Devices[0].Settings = append(cfg.Devices[0].Settings, model.DeviceSetting{Subcategory: "ldap_host", Value: "ldap.example.com", Enabled: true})
		run(t, importer(c, mapped()), cfg)
		if got := a.phones[mac1].Settings; len(got) != tc.left || imports(a) != tc.imports {
			t.Errorf("refusing %v: %v after %d imports", tc.refuses, got, imports(a))
		}
	}

	// A refusal for another reason stays one.
	a, c = newApps(t)
	a.other = []string{mac1}
	state = mapped()
	if got := run(t, importer(c, state), dstSite()); !strings.Contains(got, mac1+"=failed") || len(state.Devices) != 1 {
		t.Errorf("%s, ledger %v", got, state.Devices)
	}

	// Without an answer to the second request the phone may exist: the ledger
	// keeps it. A refused request made none.
	for status, kept := range map[int]int{503: 2, 403: 1} {
		a, c = newApps(t)
		a.refuses, a.failNext = slices.Concat(recentSettings...), status
		a.fail = map[string][]int{}
		state = mapped()
		if got := run(t, importer(c, state), dstSite()); !strings.Contains(got, mac1+"=failed") || !strings.Contains(got, mac2+"=created") || len(state.Devices) != kept {
			t.Errorf("%d: %s, ledger %v", status, got, state.Devices)
		}
	}
}
