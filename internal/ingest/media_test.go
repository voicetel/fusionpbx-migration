package ingest

import (
	"encoding/base64"
	"slices"
	"strings"
	"testing"
)

func TestAudioThatIsOggOrDamaged(t *testing.T) {
	src, err := Open(writeDump(t, `COPY public.v_recordings (recording_uuid, recording_base64) FROM stdin;
r-1	`+base64.StdEncoding.EncodeToString([]byte("OggS\x00audio"))+`
r-2	not*base64
\.
COPY public.v_voicemail_messages (voicemail_message_uuid, message_base64) FROM stdin;
m-1	%
m-2	`+base64.StdEncoding.EncodeToString([]byte("RIFFaudio"))+`
\.
`))
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	meta, err := Snapshot(src, "dump.sql", out)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"v_recordings recording_base64 of r-2", "v_voicemail_messages message_base64 of m-1"}; !slices.Equal(meta.DamagedMedia, want) {
		t.Errorf("damaged %q, want %q", meta.DamagedMedia, want)
	}
	sd, err := LoadSnapshot(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ table, column, ext string }{
		{"v_recordings", "recording_base64", ".ogg"},
		{"v_voicemail_messages", "message_base64", ".wav"},
	} {
		var files []string
		for _, row := range sd.Table(c.table) {
			if f := row[c.column]; f != "" {
				files = append(files, f)
			}
		}
		if len(files) != 1 || !strings.HasSuffix(files[0], c.ext) {
			t.Errorf("%s: files %q, want one %s", c.table, files, c.ext)
		}
	}
}
