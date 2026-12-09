package media

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"fusionpbx-migration/internal/model"
)

type fakePutter struct {
	keys []string
}

func (f *fakePutter) Put(_ context.Context, key string, body io.Reader, _ string) (string, error) {
	b, err := io.ReadAll(body)
	if err != nil {
		return "", err
	}
	f.keys = append(f.keys, key)
	_ = b
	return "https://media.example.com/" + key, nil
}

func TestUploadSetsMigratedURLsAndDedupes(t *testing.T) {
	dir := t.TempDir()
	writeMedia(t, dir, "media/v_voicemail_messages/abc.wav", []byte("RIFF-abc"))
	writeMedia(t, dir, "media/v_voicemail_messages/def.wav", []byte("RIFF-def"))
	writeMedia(t, dir, "media/v_voicemail_greetings/ghi.wav", []byte("RIFF-ghi"))

	cfg := &model.Config{
		Voicemails: []model.Voicemail{{
			UUID: "v1", Extension: "1000",
			Messages: []model.VoicemailMessage{
				{UUID: "m1", MediaFile: "media/v_voicemail_messages/abc.wav"},
				{UUID: "m2", MediaFile: "media/v_voicemail_messages/abc.wav"}, // duplicate audio
				{UUID: "m3", MediaFile: "media/v_voicemail_messages/def.wav"},
			},
		}},
		VoicemailGreetings: []model.VoicemailGreeting{
			{UUID: "g1", MediaFile: "media/v_voicemail_greetings/ghi.wav"},
		},
	}

	f := &fakePutter{}
	n, err := Upload(context.Background(), cfg, dir, f, "vm")
	if err != nil {
		t.Fatal(err)
	}
	// abc + def + ghi = 3 unique objects (m2 dedupes against m1).
	if n != 3 || len(f.keys) != 3 {
		t.Fatalf("uploaded %d (%v), want 3", n, f.keys)
	}
	if got := cfg.Voicemails[0].Messages[0].MigratedURL; got != "https://media.example.com/vm/media/v_voicemail_messages/abc.wav" {
		t.Errorf("m1 url = %q", got)
	}
	if got := cfg.Voicemails[0].Messages[1].MigratedURL; got != cfg.Voicemails[0].Messages[0].MigratedURL {
		t.Errorf("duplicate m2 should share m1's URL, got %q", got)
	}
	if got := cfg.VoicemailGreetings[0].MigratedURL; got != "https://media.example.com/vm/media/v_voicemail_greetings/ghi.wav" {
		t.Errorf("greeting url = %q", got)
	}
}

func TestUploadSkipsExistingURLsAndEmptyMedia(t *testing.T) {
	dir := t.TempDir()
	cfg := &model.Config{
		Voicemails: []model.Voicemail{{
			UUID: "v1",
			Messages: []model.VoicemailMessage{
				{UUID: "m1", MediaFile: "media/v_voicemail_messages/abc.wav", MigratedURL: "https://already.done/x"},
				{UUID: "m2"}, // no media file
			},
		}},
	}
	f := &fakePutter{}
	n, err := Upload(context.Background(), cfg, dir, f, "")
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("uploaded %d, want 0 (existing URL + empty media are skipped)", n)
	}
}

func writeMedia(t *testing.T, dir, rel string, data []byte) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestUploadCoversRecordingsAndMailboxNames(t *testing.T) {
	dir := t.TempDir()
	writeMedia(t, dir, "media/v_recordings/rec.wav", []byte("RIFF-rec"))
	writeMedia(t, dir, "media/v_voicemails/name.wav", []byte("RIFF-name"))

	cfg := &model.Config{
		Voicemails: []model.Voicemail{{
			UUID: "v1", NameFile: "media/v_voicemails/name.wav",
		}},
		Recordings: []model.Recording{{
			UUID: "r1", MediaFile: "media/v_recordings/rec.wav",
		}},
	}
	f := &fakePutter{}
	n, err := Upload(context.Background(), cfg, dir, f, "")
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("uploaded %d, want 2 (name + recording)", n)
	}
	if cfg.Voicemails[0].NameURL == "" {
		t.Error("mailbox name URL not set")
	}
	if cfg.Recordings[0].MigratedURL == "" {
		t.Error("recording URL not set")
	}
}
