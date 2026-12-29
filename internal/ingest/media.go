package ingest

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// mediaDir is the subdirectory of a snapshot where extracted base64 audio is
// written. Files under it are the customer's recordings (voicemail messages
// and greetings, the recording library, mailbox names): private, 0600, and
// referenced by relative path from the table JSON.
const mediaDir = "media"

// extractMedia decodes each media column of a table's rows and writes the
// bytes to <outDir>/media/<table>/<sha256-prefix>.<ext>. The column value is
// replaced with the relative path ("" stays ""). Identical audio is written
// once. A value that is not base64 is left out, and damaged names it
// ("v_recordings recording_base64 of <uuid>").
func extractMedia(outDir, table string, media []string, rows []map[string]string) (damaged []string, err error) {
	if len(media) == 0 {
		return nil, nil
	}
	dir := filepath.Join(outDir, mediaDir, table)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("ingest: mkdir %s: %w", dir, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil { // #nosec G302 -- directory: 0700 intended, files inside are 0600
		return nil, fmt.Errorf("ingest: chmod %s: %w", dir, err)
	}
	for _, row := range rows {
		for _, col := range media {
			v := row[col]
			if v == "" {
				continue
			}
			b, err := decodeBase64(v)
			if err != nil {
				damaged = append(damaged, fmt.Sprintf("%s %s of %s", table, col, row[rowKey(table)]))
			}
			if err != nil || len(b) == 0 {
				row[col] = ""
				continue
			}
			sum := sha256.Sum256(b)
			name := hex.EncodeToString(sum[:16]) + audioExt(b)
			path := filepath.Join(dir, name)
			// A run that was stopped may have left a shorter file.
			if info, err := os.Stat(path); err != nil || info.Size() != int64(len(b)) {
				if err := writePrivate(path, b); err != nil {
					return nil, fmt.Errorf("ingest: write media %s: %w", name, err)
				}
			}
			row[col] = filepath.ToSlash(filepath.Join(mediaDir, table, name))
		}
	}
	return damaged, nil
}

// rowKey is the column with a row's UUID: recording_uuid for v_recordings.
func rowKey(table string) string {
	return strings.TrimSuffix(strings.TrimPrefix(table, "v_"), "s") + "_uuid"
}

// decodeBase64 accepts standard base64 with or without padding.
func decodeBase64(s string) ([]byte, error) {
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.RawStdEncoding.DecodeString(s)
}

// audioExt sniffs decoded audio bytes for the file extension. FusionPBX
// records WAV or MP3 and takes OGG uploads as well; anything else falls back to .bin
// so the bytes are preserved even when the container is unknown.
func audioExt(b []byte) string {
	if len(b) >= 4 && string(b[:4]) == "RIFF" {
		return ".wav"
	}
	if len(b) >= 4 && string(b[:4]) == "OggS" {
		return ".ogg"
	}
	if len(b) >= 3 && string(b[:3]) == "ID3" {
		return ".mp3"
	}
	if len(b) >= 2 && b[0] == 0xFF && (b[1]&0xE0) == 0xE0 {
		return ".mp3"
	}
	return ".bin"
}
