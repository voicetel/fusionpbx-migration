package ingest

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Snapshot reads every captured v_* table from src and writes it to outDir
// as <table>.json (an array of column→value objects) plus meta.json. Tables
// the source's policy excludes are only counted. sourceDesc is recorded in
// meta.json (already redacted of credentials).
//
// The snapshot holds SIP passwords and other credentials: the directory is
// created 0700 and every file 0600.
func Snapshot(src Source, sourceDesc, outDir string) (*Meta, error) {
	tables, err := src.Tables()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		return nil, fmt.Errorf("ingest: mkdir %s: %w", outDir, err)
	}
	if err := os.Chmod(outDir, 0o700); err != nil { // #nosec G302 -- directory: 0700 intended, files inside are 0600
		return nil, fmt.Errorf("ingest: chmod %s: %w", outDir, err)
	}
	// Written last: without it, model refuses what a stopped run leaves.
	if err := os.Remove(filepath.Join(outDir, "meta.json")); err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("ingest: %w", err)
	}
	meta := &Meta{
		Backend:    src.Backend(),
		CapturedAt: time.Now().UTC(),
		Source:     sourceDesc,
	}
	for _, t := range tables {
		if !src.Captures(t) {
			n, err := src.Count(t)
			switch {
			case errors.Is(err, errNoAccess):
				meta.Unreadable = append(meta.Unreadable, t)
			case err != nil:
				return nil, err
			default:
				if meta.Skipped == nil {
					meta.Skipped = map[string]int{}
				}
				meta.Skipped[t] = n
			}
			// A stale capture from an earlier run with a wider policy must
			// not be read back as current.
			_ = os.Remove(filepath.Join(outDir, t+".json"))
			continue
		}
		rows, err := src.Rows(t)
		if err != nil {
			return nil, err
		}
		if rows == nil {
			rows = []map[string]string{}
		}
		if len(rows) > 0 {
			for _, c := range src.DroppedColumns(t) {
				meta.DroppedMedia = append(meta.DroppedMedia, t+"."+c)
			}
			for _, c := range src.MediaColumns(t) {
				if _, ok := rows[0][c]; !ok {
					meta.MissingMedia = append(meta.MissingMedia, t+"."+c)
				}
			}
		}
		damaged, err := extractMedia(outDir, t, src.MediaColumns(t), rows)
		if err != nil {
			return nil, err
		}
		meta.DamagedMedia = append(meta.DamagedMedia, damaged...)
		b, err := json.MarshalIndent(rows, "", " ")
		if err != nil {
			return nil, fmt.Errorf("ingest: marshal %s: %w", t, err)
		}
		path := filepath.Join(outDir, t+".json")
		if err := writePrivate(path, append(b, '\n')); err != nil {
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
	if err := writePrivate(filepath.Join(outDir, "meta.json"), append(b, '\n')); err != nil {
		return nil, err
	}
	return meta, nil
}

// writePrivate writes data 0600, tightening the mode of an existing file.
func writePrivate(path string, data []byte) error {
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

// SnapshotDir is a snapshot directory written by Snapshot, loaded.
type SnapshotDir struct {
	Meta   Meta
	Dir    string
	tables map[string][]map[string]string
}

// LoadSnapshot re-reads a snapshot directory written by Snapshot.
func LoadSnapshot(dir string) (*SnapshotDir, error) {
	b, err := os.ReadFile(filepath.Join(dir, "meta.json")) // #nosec G304 -- operator-supplied path
	if err != nil {
		return nil, fmt.Errorf("ingest: read snapshot meta: %w", err)
	}
	var meta Meta
	if err := json.Unmarshal(b, &meta); err != nil {
		return nil, fmt.Errorf("ingest: parse snapshot meta: %w", err)
	}
	sd := &SnapshotDir{Meta: meta, Dir: dir, tables: map[string][]map[string]string{}}
	for _, t := range meta.Tables {
		if !isSafeTableName(t) {
			return nil, fmt.Errorf("ingest: snapshot meta lists invalid table name %q", t)
		}
		tb, err := os.ReadFile(filepath.Join(dir, t+".json")) // #nosec G304 -- validated table name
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

// SkippedTables lists the tables the ingest policy counted but did not
// capture, sorted, with their row counts.
func (sd *SnapshotDir) SkippedTables() ([]string, map[string]int) {
	return sortedKeys(sd.Meta.Skipped), sd.Meta.Skipped
}
