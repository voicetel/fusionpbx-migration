package ingest

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Snapshot reads every v_* table from src and writes it to outDir as
// <table>.json (an array of column→value objects) plus meta.json.
// sourceDesc is recorded in meta.json (already redacted of credentials).
func Snapshot(src Source, sourceDesc, outDir string) (*Meta, error) {
	tables, err := src.Tables()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, fmt.Errorf("ingest: mkdir %s: %w", outDir, err)
	}
	meta := &Meta{
		Backend:    src.Backend(),
		CapturedAt: time.Now().UTC(),
		Source:     sourceDesc,
	}
	for _, t := range tables {
		rows, err := src.Rows(t)
		if err != nil {
			return nil, err
		}
		b, err := json.MarshalIndent(rows, "", " ")
		if err != nil {
			return nil, fmt.Errorf("ingest: marshal %s: %w", t, err)
		}
		path := filepath.Join(outDir, t+".json")
		if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
			return nil, fmt.Errorf("ingest: write %s: %w", path, err)
		}
		meta.Tables = append(meta.Tables, t)
		if t == "v_domains" {
			meta.Domains = len(rows)
		}
	}
	sort.Strings(meta.Tables)
	if v, err := src.DetectVersion(); err == nil {
		meta.Version = v
	}
	b, err := json.MarshalIndent(meta, "", " ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(outDir, "meta.json"), append(b, '\n'), 0o644); err != nil {
		return nil, err
	}
	return meta, nil
}

// LoadSnapshot re-reads a snapshot directory written by Snapshot.
type SnapshotDir struct {
	Meta   Meta
	Dir    string
	tables map[string][]map[string]string
}

func LoadSnapshot(dir string) (*SnapshotDir, error) {
	b, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	if err != nil {
		return nil, fmt.Errorf("ingest: read snapshot meta: %w", err)
	}
	var meta Meta
	if err := json.Unmarshal(b, &meta); err != nil {
		return nil, fmt.Errorf("ingest: parse snapshot meta: %w", err)
	}
	sd := &SnapshotDir{Meta: meta, Dir: dir, tables: map[string][]map[string]string{}}
	for _, t := range meta.Tables {
		tb, err := os.ReadFile(filepath.Join(dir, t+".json"))
		if err != nil {
			return nil, fmt.Errorf("ingest: read snapshot table %s: %w", t, err)
		}
		var rows []map[string]string
		if err := json.Unmarshal(tb, &rows); err != nil {
			return nil, fmt.Errorf("ingest: parse snapshot table %s: %w", t, err)
		}
		sd.tables[t] = rows
	}
	return sd, nil
}

// Table returns the rows of one table (nil when absent).
func (sd *SnapshotDir) Table(name string) []map[string]string {
	return sd.tables[name]
}

// Tables lists every captured table.
func (sd *SnapshotDir) Tables() []string { return sd.Meta.Tables }
