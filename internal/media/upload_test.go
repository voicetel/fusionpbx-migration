package media

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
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

func TestS3ObjectURLUsesPathStyleForDottedBucket(t *testing.T) {
	for _, tc := range []struct {
		bucket, region, key, want string
	}{
		{"media-bucket", "us-west-2", "vm/a+b.wav", "https://media-bucket.s3.us-west-2.amazonaws.com/vm/a%2Bb.wav"},
		{"audio.example.com", "us-west-2", "vm/a+b.wav", "https://s3.us-west-2.amazonaws.com/audio.example.com/vm/a%2Bb.wav"},
	} {
		p := &S3Putter{Bucket: tc.bucket, Region: tc.region}
		if got := p.objectURL(tc.key); got != tc.want {
			t.Errorf("bucket %q objectURL = %q, want %q", tc.bucket, got, tc.want)
		}
	}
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

// Every field of the IR that names an extracted file must be uploaded, or
// its audio is lost when the source is retired.
func TestUploadCoversEveryMediaField(t *testing.T) {
	dir := t.TempDir()
	files := 0
	var fill func(v reflect.Value, path string)
	fill = func(v reflect.Value, path string) {
		for i := range v.NumField() {
			f, name := v.Field(i), v.Type().Field(i).Name
			switch {
			case f.Kind() == reflect.String && (name == "MediaFile" || strings.HasSuffix(name, "File") && name != "AttachFile"):
				rel := "media/" + path + name + ".wav"
				writeMedia(t, dir, rel, []byte(rel))
				f.SetString(rel)
				files++
			case f.Kind() == reflect.Slice && f.Type().Elem().Kind() == reflect.Struct:
				f.Set(reflect.MakeSlice(f.Type(), 1, 1))
				fill(f.Index(0), path+name+"-")
			}
		}
	}
	cfg := &model.Config{}
	fill(reflect.ValueOf(cfg).Elem(), "")
	f := &fakePutter{}
	n, err := Upload(context.Background(), cfg, dir, f, "")
	if err != nil {
		t.Fatal(err)
	}
	if files < 5 || n != files {
		t.Errorf("the IR names %d audio files, %d were uploaded: %v", files, n, f.keys)
	}
	if n, err = Upload(context.Background(), cfg, dir, f, ""); err != nil || n != 0 {
		t.Errorf("second run uploaded %d (%v)", n, err)
	}
}

func TestUploadKeepsWhatWasDoneBeforeAnError(t *testing.T) {
	dir := t.TempDir()
	writeMedia(t, dir, "a.wav", []byte("a"))
	cfg := &model.Config{Recordings: []model.Recording{{MediaFile: "a.wav"}, {MediaFile: "missing.wav"}}}
	n, err := Upload(context.Background(), cfg, dir, &fakePutter{}, "")
	if err == nil || n != 1 || cfg.Recordings[0].MigratedURL == "" {
		t.Errorf("n = %d, err = %v, %+v", n, err, cfg.Recordings)
	}
}

func TestUploadRecordings(t *testing.T) {
	dir := t.TempDir()
	writeMedia(t, dir, "copy/pbx.example.com/welcome.wav", []byte("RIFF"))
	writeMedia(t, dir, "copy/pbx.example.com/old.wav", []byte("RIFF"))
	writeMedia(t, dir, "secret.wav", []byte("RIFF"))
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Recordings: []model.Recording{
			{UUID: "r1", DomainUUID: "d1", Filename: "welcome.wav"},
			{UUID: "r2", DomainUUID: "d1", Filename: "old.wav", MigratedURL: "https://media.example.com/old.wav"},
			{UUID: "r3", DomainUUID: "d1", Filename: "gone.wav"},
		},
	}
	f := &fakePutter{}
	n, missing, err := UploadRecordings(context.Background(), cfg, filepath.Join(dir, "copy"), f, "acme")
	if err != nil || n != 1 || !reflect.DeepEqual(missing, []string{"pbx.example.com/gone.wav"}) {
		t.Fatalf("uploaded %d, missing %v, %v", n, missing, err)
	}
	if got := cfg.Recordings[0].MigratedURL; got != "https://media.example.com/acme/recordings/pbx.example.com/welcome.wav" {
		t.Errorf("url = %q", got)
	}

	// A file name from the database does not lead out of the directory.
	cfg.Recordings = []model.Recording{{UUID: "r4", DomainUUID: "d1", Filename: "../../secret.wav"}}
	if n, _, err := UploadRecordings(context.Background(), cfg, filepath.Join(dir, "copy"), f, ""); err == nil || n != 0 {
		t.Errorf("a path outside: uploaded %d, %v", n, err)
	}
}

func TestUploadVoicemail(t *testing.T) {
	for _, inner := range []string{"", "default/"} {
		dir := t.TempDir()
		box := inner + "pbx.example.com/1000/"
		for _, name := range []string{"greeting_1.wav", "msg_m1.mp3", "intro_m1.wav", "recorded_name.wav"} {
			writeMedia(t, dir, box+name, []byte("RIFF"))
		}
		cfg := &model.Config{
			Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
			VoicemailGreetings: []model.VoicemailGreeting{
				{UUID: "g1", DomainUUID: "d1", Mailbox: "1000", GreetingID: "1"},
				{UUID: "g2", DomainUUID: "d1", Mailbox: "1000", GreetingID: "2"},
			},
			Voicemails: []model.Voicemail{
				{UUID: "v1", DomainUUID: "d1", Extension: "1000", Messages: []model.VoicemailMessage{{UUID: "m1"}, {UUID: "m2"}}},
				{UUID: "v2", DomainUUID: "d1", Extension: "1001"},
			},
		}
		n, missing, err := UploadVoicemail(context.Background(), cfg, dir, &fakePutter{}, "")
		if err != nil || n != 4 || !reflect.DeepEqual(missing, []string{"pbx.example.com/1000/greeting_2.ogg", "pbx.example.com/1000/msg_m2.wav"}) {
			t.Fatalf("%q: uploaded %d, missing %v, %v", inner, n, missing, err)
		}
		const base = "https://media.example.com/voicemail/pbx.example.com/1000/"
		v := cfg.Voicemails[0]
		got := []string{cfg.VoicemailGreetings[0].MigratedURL, v.Messages[0].MigratedURL, v.Messages[0].IntroURL, v.NameURL}
		if want := []string{base + "greeting_1.wav", base + "msg_m1.mp3", base + "intro_m1.wav", base + "recorded_name.wav"}; !reflect.DeepEqual(got, want) {
			t.Errorf("urls = %v", got)
		}
	}
}

func TestUploadGreetingFiles(t *testing.T) {
	dir := t.TempDir()
	const box = "pbx.example.com/1000/"
	for _, name := range []string{"greeting_1.ogg", "holiday.wav", "greeting_2.wav", "greeting_3.mp3",
		"greeting_5.wav", "greeting_5.mp3", "greeting_5.ogg", "greeting_6.wav", "greeting_6.mp3"} {
		writeMedia(t, dir, box+name, []byte("audio"))
	}
	greeting := func(id, file string) model.VoicemailGreeting {
		return model.VoicemailGreeting{UUID: id, DomainUUID: "d1", Mailbox: "1000", GreetingID: id, Filename: file}
	}
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		VoicemailGreetings: []model.VoicemailGreeting{
			greeting("1", ""), greeting("2", "holiday.wav"), greeting("3", "greeting_3.wav"), greeting("4", "../../secret.wav"),
			greeting("5", "greeting_5.wav"), greeting("6", "")},
	}
	_, missing, err := UploadVoicemail(context.Background(), cfg, dir, &fakePutter{}, "")
	if err != nil || !reflect.DeepEqual(missing, []string{box + "secret.wav"}) {
		t.Fatalf("missing %v, %v", missing, err)
	}
	for i, want := range []string{"greeting_1.ogg", "holiday.wav", "greeting_3.mp3", "", "greeting_5.ogg", "greeting_6.mp3"} {
		if got := cfg.VoicemailGreetings[i].MigratedURL; want == "" && got != "" || !strings.HasSuffix(got, want) {
			t.Errorf("greeting %d: %q, want %s", i+1, got, want)
		}
	}
	if got := contentType("a.OGG"); got != "audio/ogg" {
		t.Errorf("content type %s", got)
	}
}

func TestObjectURL(t *testing.T) {
	p := &S3Putter{Bucket: "b", Region: "us-east-1"}
	for key, want := range map[string]string{
		"a/b.wav":        "/a/b.wav",
		"a/day + #1.wav": "/a/day%20%2B%20%231.wav",
		"a/50%2B.wav":    "/a/50%252B.wav",
	} {
		if got := p.objectURL(key); got != "https://b.s3.us-east-1.amazonaws.com"+want {
			t.Errorf("%q: %s", key, got)
		}
	}
}
