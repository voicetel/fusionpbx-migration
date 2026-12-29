package model

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// Fills every list of Config that has domain-scoped items with one item per
// domain, so that a list added later cannot be forgotten in SelectDomains.
func TestSelectDomainsCoversEveryList(t *testing.T) {
	cfg := &Config{}
	v := reflect.ValueOf(cfg).Elem()
	lists := 0
	for i := range v.NumField() {
		f := v.Field(i)
		if f.Kind() != reflect.Slice || f.Type().Elem().Kind() != reflect.Struct {
			continue
		}
		if _, ok := f.Type().Elem().FieldByName("DomainUUID"); !ok {
			continue
		}
		lists++
		for _, d := range []string{"other", "mine", ""} {
			item := reflect.New(f.Type().Elem()).Elem()
			item.FieldByName("DomainUUID").SetString(d)
			item.FieldByName("UUID").SetString(v.Type().Field(i).Name + "-" + d)
			f.Set(reflect.Append(f, item))
		}
	}
	if lists < 15 {
		t.Fatalf("only %d domain-scoped lists found", lists)
	}
	cfg.Domains = []Domain{
		{UUID: "other", Name: "other.example.com", Settings: map[string]string{"global.a/b/c": "1", "own/x/y": "2"}},
		{UUID: "mine", Name: "mine.example.com"},
	}
	cfg.Unmapped = []UnmappedRow{{UUID: "u1", Fields: map[string]string{"domain_uuid": "other"}}, {UUID: "u2", Table: "v_x"}}
	cfg.Warnings = []Warning{{ObjectID: "Dialplans-other"}, {ObjectID: "Dialplans-mine"}, {Detail: "general"}}
	before, _ := json.Marshal(cfg)

	got, err := SelectDomains(cfg, []string{"MINE.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(got)
	if strings.Contains(string(raw), "other") {
		t.Errorf("the other domain is still in the result: %s", raw)
	}
	g := reflect.ValueOf(got).Elem()
	for i := range g.NumField() {
		f := g.Field(i)
		if f.Kind() == reflect.Slice && f.Type().Elem().Kind() == reflect.Struct {
			if _, ok := f.Type().Elem().FieldByName("DomainUUID"); ok && f.Len() != 2 {
				t.Errorf("%s has %d items, want its own and the global one", g.Type().Field(i).Name, f.Len())
			}
		}
	}
	if s := got.Domains[0].Settings; len(s) != 1 || s["global.a/b/c"] != "1" {
		t.Errorf("default settings = %v", s)
	}
	if len(got.Warnings) != 2 || len(got.Unmapped) != 1 {
		t.Errorf("warnings = %v, unmapped = %v", got.Warnings, got.Unmapped)
	}
	if after, _ := json.Marshal(cfg); string(after) != string(before) {
		t.Error("the input was changed")
	}
	if _, err := SelectDomains(cfg, []string{"nope"}); err == nil {
		t.Error("an unknown domain was accepted")
	}
}

// An outbound route can dial a gateway of a domain that is not selected.
func TestSelectDomainsKeepsGatewayInUse(t *testing.T) {
	const used, unused = "5F1C1C0E-0000-4000-8000-000000000001", "5f1c1c0e-0000-4000-8000-000000000002"
	cfg := &Config{
		Domains: []Domain{{UUID: "a", Name: "a"}, {UUID: "b", Name: "b"}},
		Gateways: []Gateway{
			{UUID: used, DomainUUID: "a", Name: "carrier", Password: "x"},
			{UUID: unused, DomainUUID: "a", Name: "spare"},
		},
		Dialplans: []Dialplan{
			{UUID: "db", DomainUUID: "b", Details: []DialplanDetail{{Data: "sofia/gateway/" + strings.ToLower(used) + "/$1"}}},
			{UUID: "da", DomainUUID: "a", Details: []DialplanDetail{{Data: "sofia/gateway/" + unused + "/$1"}}},
		},
		Warnings: []Warning{{ObjectID: used}, {ObjectID: unused}},
	}
	got, err := SelectDomains(cfg, []string{"b"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Gateways) != 1 || got.Gateways[0].UUID != used || got.Gateways[0].Password != "" {
		t.Errorf("gateways = %+v, want the one in use, without its password", got.Gateways)
	}
	if len(got.Warnings) != 1 || got.Warnings[0].ObjectID != used {
		t.Errorf("warnings = %+v, want the kept gateway's", got.Warnings)
	}
	if cfg.Gateways[0].Password != "x" {
		t.Error("the input was changed")
	}
	if got, err = SelectDomains(cfg, []string{"a"}); err != nil || len(got.Gateways) != 2 || got.Gateways[0].Password != "x" {
		t.Errorf("own gateways = %+v, %v", got.Gateways, err)
	}
}

// A phone that was moved to another domain can still have its old profile.
func TestSelectDomainsKeepsProfileInUse(t *testing.T) {
	cfg := &Config{
		Domains: []Domain{{UUID: "a", Name: "a"}, {UUID: "b", Name: "b"}},
		DeviceProfiles: []DeviceProfile{
			{UUID: "used", DomainUUID: "a"},
			{UUID: "unused", DomainUUID: "a"},
			{UUID: "own", DomainUUID: "b"},
		},
		Devices: []Device{
			{UUID: "moved", DomainUUID: "b", ProfileUUID: "used"},
			{UUID: "stayed", DomainUUID: "a", ProfileUUID: "unused"},
		},
	}
	got, err := SelectDomains(cfg, []string{"b"})
	if err != nil {
		t.Fatal(err)
	}
	if p := got.DeviceProfiles; len(p) != 2 || p[0].UUID != "used" || p[1].UUID != "own" {
		t.Errorf("profiles = %+v, want used and own", p)
	}
}
