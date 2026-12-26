// Package devices translates FusionPBX IR devices into VoiceML desk-phone
// import documents (pure offline translation, no network calls).
//
// Catalogue provenance decision (task #2): this package vendors a compact
// derived catalogue (catalogue.json, embedded at build time) rather than
// fetching the template catalogue over the network during translation. It
// records the upstream repository, commit and sha256 of
// internal/deskprovision/fusionpbx/manifest.json and pins three things:
//   - every stock model ID (388, case-sensitive vendor/family);
//   - the 7 ModelUnsupported models that never render on the target and their
//     upstream refusal reasons;
//   - the exact setting names the target accepts (global allowlist union
//     vendor-prefixed names present as $name in the pinned stock templates),
//     plus retired legacy template IDs and their documented fallback models.
//
// The import executor (task #3) validates against the live import API's
// catalogue endpoint before sending when live checking is desired; golden
// tests and offline planning stay deterministic and network-free here.
package devices

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"sync"
)

//go:embed catalogue.json
var embeddedCatalogue []byte

// catalogueFile is the on-disk shape of the vendored catalogue.json.
type catalogueFile struct {
	SourceRepo      string            `json:"source_repo"`
	SourceCommit    string            `json:"source_commit"`
	ManifestPath    string            `json:"manifest_path"`
	ManifestSHA256  string            `json:"manifest_sha256"`
	Models          []string          `json:"models"`
	DisabledModels  map[string]string `json:"disabled_models"`
	AllowedSettings []string          `json:"allowed_settings"`
	LegacyTargets   map[string]string `json:"legacy_targets"`
}

// targetCatalogue holds lookup sets derived from catalogue.json.
type targetCatalogue struct {
	meta     catalogueFile
	models   map[string]bool // all stock model IDs, including disabled ones
	disabled map[string]bool // subset that cannot render on the target
	settings map[string]bool // setting names accepted by the target
}

var loadCatalogue = sync.OnceValues(func() (*targetCatalogue, error) {
	return parseCatalogue(embeddedCatalogue)
})

func parseCatalogue(data []byte) (*targetCatalogue, error) {
	var f catalogueFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("devices: decode embedded catalogue: %w", err)
	}
	if len(f.Models) == 0 || len(f.DisabledModels) == 0 || len(f.AllowedSettings) == 0 || f.ManifestSHA256 == "" || f.SourceCommit == "" {
		return nil, fmt.Errorf("devices: embedded catalogue is incomplete")
	}
	c := &targetCatalogue{
		meta:     f,
		models:   make(map[string]bool, len(f.Models)),
		disabled: make(map[string]bool, len(f.DisabledModels)),
		settings: make(map[string]bool, len(f.AllowedSettings)),
	}
	for _, id := range f.Models {
		c.models[id] = true
	}
	for id := range f.DisabledModels {
		if !c.models[id] {
			return nil, fmt.Errorf("devices: disabled model %q is not in the catalogue model list", id)
		}
		c.disabled[id] = true
	}
	for _, s := range f.AllowedSettings {
		c.settings[s] = true
	}
	return c, nil
}

// supportedModel reports whether id is a stock model ID that actually renders
// on the target (in the catalogue and not one of ModelUnsupported).
func (c *targetCatalogue) supportedModel(id string) bool {
	return c.models[id] && !c.disabled[id]
}

// targetKeyCategories are the key categories accepted by the target's
// DecodeKeys validator (internal/deskprovision/values.go).
var targetKeyCategories = map[string]bool{
	"line": true, "memory": true, "programmable": true, "expansion": true,
	"expansion-1": true, "expansion-2": true, "expansion-3": true,
	"expansion-4": true, "expansion-5": true, "expansion-6": true,
}
