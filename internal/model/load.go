package model

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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

// StripSecrets returns a deep-enough copy of cfg with every credential the
// runtime does not need removed: extension SIP passwords, device and device-line
// passwords, gateway passwords and Unmapped raw rows. fusion-runtime only needs
// routing data; the PINs it does evaluate (call-flow PINs, conference room PINs,
// v_pin_numbers, and voicemail PINs — the *97 retrieval checks them) are kept
// because the call path checks them.
func StripSecrets(cfg *Config) *Config {
	out := *cfg
	out.Meta.SecretsStripped = true
	out.Extensions = append([]Extension(nil), cfg.Extensions...)
	for i := range out.Extensions {
		out.Extensions[i].Password = ""
	}
	out.Devices = append([]Device(nil), cfg.Devices...)
	for i := range out.Devices {
		out.Devices[i].Password = ""
		out.Devices[i].Lines = append([]DeviceLine(nil), cfg.Devices[i].Lines...)
		for j := range out.Devices[i].Lines {
			out.Devices[i].Lines[j].Password = ""
		}
		out.Devices[i].Keys = append([]DeviceKey(nil), cfg.Devices[i].Keys...)
		out.Devices[i].Settings = append([]DeviceSetting(nil), cfg.Devices[i].Settings...)
	}
	out.DeviceProfiles = append([]DeviceProfile(nil), cfg.DeviceProfiles...)
	for i := range out.DeviceProfiles {
		out.DeviceProfiles[i].Keys = append([]DeviceKey(nil), cfg.DeviceProfiles[i].Keys...)
		out.DeviceProfiles[i].Settings = append([]DeviceSetting(nil), cfg.DeviceProfiles[i].Settings...)
	}
	out.Gateways = append([]Gateway(nil), cfg.Gateways...)
	for i := range out.Gateways {
		out.Gateways[i].Password = ""
	}
	out.Voicemails = append([]Voicemail(nil), cfg.Voicemails...)
	out.Unmapped = nil
	return &out
}

// HasSecrets reports whether cfg still carries credentials StripSecrets
// would remove.
func HasSecrets(cfg *Config) bool {
	for _, e := range cfg.Extensions {
		if e.Password != "" {
			return true
		}
	}
	for _, d := range cfg.Devices {
		if d.Password != "" {
			return true
		}
		for _, line := range d.Lines {
			if line.Password != "" {
				return true
			}
		}
	}
	for _, g := range cfg.Gateways {
		if g.Password != "" {
			return true
		}
	}
	return false
}
