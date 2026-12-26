package model

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Load reads an IR document (runtime.json / ir.json) from disk.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path) // #nosec G304 -- operator-supplied path
	if err != nil {
		return nil, fmt.Errorf("model: read %s: %w", path, err)
	}
	var cfg Config
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, fmt.Errorf("model: parse %s: %w", path, err)
	}
	return &cfg, nil
}

// Save writes an IR document to disk (indented for diffability). The IR
// carries SIP and gateway credentials, so the file is created 0600 and
// replaced atomically (temp file + rename) so a crash never leaves a
// truncated document behind.
func Save(path string, cfg *Config) error {
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("model: marshal: %w", err)
	}
	if err := WriteFileAtomic(path, append(b, '\n'), 0o600); err != nil {
		return fmt.Errorf("model: write %s: %w", path, err)
	}
	return nil
}

// WriteFileAtomic writes data to a temp file in path's directory with the
// given mode, fsyncs it and renames it over path.
func WriteFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	cleanup := func() { _ = os.Remove(name) }
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(name, path); err != nil {
		cleanup()
		return err
	}
	return nil
}

// StripSecrets returns a copy of cfg for fusion-runtime, without the secrets
// it has no use for: SIP passwords of extensions, devices and gateways,
// settings and switch variables that hold a password or key (mail server,
// provisioning, API providers), and Unmapped raw rows.
//
// The result is still confidential. It keeps the PINs the call path checks:
// voicemail (*97), conference room, call flow and v_pin_numbers.
func StripSecrets(cfg *Config) *Config {
	out := *cfg
	out.Meta.SecretsStripped = true
	out.Domains = slices.Clone(cfg.Domains)
	for i := range out.Domains {
		out.Domains[i].Settings = maps.Clone(cfg.Domains[i].Settings)
		maps.DeleteFunc(out.Domains[i].Settings, func(key, _ string) bool { return secretSetting(key) })
	}
	out.Extensions = slices.Clone(cfg.Extensions)
	for i := range out.Extensions {
		out.Extensions[i].Password = ""
		out.Extensions[i].Vars = maps.Clone(out.Extensions[i].Vars)
		maps.DeleteFunc(out.Extensions[i].Vars, func(name, _ string) bool { return secretSetting(name) })
		out.Extensions[i].ParamNames = slices.Clone(out.Extensions[i].ParamNames)
	}
	out.Devices = slices.Clone(cfg.Devices)
	for i := range out.Devices {
		d := &out.Devices[i]
		d.Password = ""
		d.Lines = slices.Clone(d.Lines)
		for j := range d.Lines {
			d.Lines[j].Password = ""
		}
		d.Settings = withoutSecrets(d.Settings)
	}
	out.DeviceProfiles = slices.Clone(cfg.DeviceProfiles)
	for i := range out.DeviceProfiles {
		out.DeviceProfiles[i].Settings = withoutSecrets(out.DeviceProfiles[i].Settings)
	}
	out.Gateways = slices.Clone(cfg.Gateways)
	for i := range out.Gateways {
		out.Gateways[i].Password = ""
	}
	out.Variables = maps.Clone(cfg.Variables)
	maps.DeleteFunc(out.Variables, func(name, _ string) bool { return secretSetting(name) })
	out.Unmapped = nil
	return &out
}

// HasSecrets reports whether cfg still carries something StripSecrets would
// remove. The PINs it keeps do not count.
func HasSecrets(cfg *Config) bool {
	for name := range cfg.Variables {
		if secretSetting(name) {
			return true
		}
	}
	return slices.ContainsFunc(cfg.Domains, func(d Domain) bool {
		for key := range d.Settings {
			if secretSetting(key) {
				return true
			}
		}
		return false
	}) ||
		slices.ContainsFunc(cfg.Extensions, func(e Extension) bool {
			if e.Password != "" {
				return true
			}
			for name := range e.Vars {
				if secretSetting(name) {
					return true
				}
			}
			return false
		}) ||
		slices.ContainsFunc(cfg.Devices, func(d Device) bool {
			return d.Password != "" || slices.ContainsFunc(d.Settings, isSecretSetting) ||
				slices.ContainsFunc(d.Lines, func(l DeviceLine) bool { return l.Password != "" })
		}) ||
		slices.ContainsFunc(cfg.DeviceProfiles, func(p DeviceProfile) bool { return slices.ContainsFunc(p.Settings, isSecretSetting) }) ||
		slices.ContainsFunc(cfg.Gateways, func(g Gateway) bool { return g.Password != "" })
}

// secretSetting reports whether a setting holds a credential, by its name
// (a "category/subcategory/name" key or a plain one). It errs on the side of
// removing: policies such as password_length go too, and nothing in the
// runtime reads them.
func secretSetting(key string) bool {
	k := strings.ToLower(key)
	for _, word := range []string{"password", "passwd", "secret", "api_key", "apikey", "private_key", "token", "credential"} {
		if strings.Contains(k, word) {
			return true
		}
	}
	return false
}

func isSecretSetting(s DeviceSetting) bool {
	return secretSetting(s.Subcategory) || secretSetting(s.Name)
}

func withoutSecrets(in []DeviceSetting) []DeviceSetting {
	return slices.DeleteFunc(slices.Clone(in), isSecretSetting)
}
