package ingest

import (
	"database/sql"
	"encoding/base64"
	"path/filepath"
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

// Audio in columns the policy does not know is not captured, which must show.
func TestUnknownAndMissingMediaColumns(t *testing.T) {
	dump := writeDump(t, `COPY public.v_recordings (recording_uuid, recording_base64) FROM stdin;
r-1	
\.
COPY public.v_voicemail_messages (voicemail_message_uuid, message_data_base64, message_intro_base64) FROM stdin;
m-1	UklGRg==	
\.
COPY public.v_voicemail_greetings (voicemail_greeting_uuid, sound_base64) FROM stdin;
\.
COPY public.v_fax_files (fax_file_uuid, fax_base64) FROM stdin;
f-1	UklGRg==
\.
`)
	lite := filepath.Join(t.TempDir(), "fusionpbx.db")
	db, err := sql.Open("sqlite", lite)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{
		`create table v_recordings (recording_uuid text, recording_base64 text)`,
		`insert into v_recordings values ('r-1', null)`,
		`create table v_voicemail_messages (voicemail_message_uuid text, message_data_base64 text, message_intro_base64 text)`,
		`insert into v_voicemail_messages values ('m-1', 'UklGRg==', null)`,
		`create table v_voicemail_greetings (voicemail_greeting_uuid text, sound_base64 text)`,
		`create table v_fax_files (fax_file_uuid text, fax_base64 text)`,
		`insert into v_fax_files values ('f-1', 'UklGRg==')`,
	} {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{dump, lite} {
		src, err := Open(source)
		if err != nil {
			t.Fatal(err)
		}
		meta, err := Snapshot(src, "test", t.TempDir())
		_ = src.Close()
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"v_voicemail_messages.message_data_base64"}; !slices.Equal(meta.DroppedMedia, want) {
			t.Errorf("%s: dropped %q, want %q", meta.Backend, meta.DroppedMedia, want)
		}
		if want := []string{"v_voicemail_messages.message_base64"}; !slices.Equal(meta.MissingMedia, want) {
			t.Errorf("%s: missing %q, want %q", meta.Backend, meta.MissingMedia, want)
		}
	}
}
