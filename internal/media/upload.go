// Package media uploads extracted FusionPBX audio (voicemail messages and
// greetings) to a customer's media store and records the resulting URL in the
// IR. The audio itself never lives in the IR — ingest extracts it to files
// and this step copies those files out, so a migration can retire the source
// database without losing any recording.
package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"fusionpbx-migration/internal/model"
)

// Putter stores one object and returns its fetchable URL.
type Putter interface {
	Put(ctx context.Context, key string, body io.Reader, contentType string) (string, error)
}

// S3Putter puts objects into an S3 bucket through the default credential
// chain (the host's instance role or ambient credentials) and returns the
// public https object URL. Bucket permissions (public GetObject vs. signed
// access) are the operator's choice on the bucket.
type S3Putter struct {
	Client *s3.Client
	Bucket string
	Region string
}

// NewS3Putter builds an S3Putter for the given bucket and region.
func NewS3Putter(ctx context.Context, bucket, region string) (*S3Putter, error) {
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(region))
	if err != nil {
		return nil, fmt.Errorf("media: load aws config: %w", err)
	}
	return &S3Putter{Client: s3.NewFromConfig(cfg), Bucket: bucket, Region: region}, nil
}

// Put uploads one object and returns its https object URL.
func (p *S3Putter) Put(ctx context.Context, key string, body io.Reader, contentType string) (string, error) {
	if _, err := p.Client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:      aws.String(p.Bucket),
		Key:         aws.String(key),
		Body:        body,
		ContentType: aws.String(contentType),
	}); err != nil {
		return "", fmt.Errorf("media: put s3://%s/%s: %w", p.Bucket, key, err)
	}
	return p.objectURL(key), nil
}

// objectURL is where an object is fetched from. S3 reads a "+" in a path as a
// space, which a URL path otherwise need not escape. A bucket name with a dot
// cannot be a virtual-host label under the *.s3.<region>.amazonaws.com
// certificate, so it uses the path form (as the AWS SDK does).
func (p *S3Putter) objectURL(key string) string {
	if strings.Contains(p.Bucket, ".") {
		path := strings.ReplaceAll((&url.URL{Path: "/" + p.Bucket + "/" + key}).EscapedPath(), "+", "%2B")
		return fmt.Sprintf("https://s3.%s.amazonaws.com%s", p.Region, path)
	}
	path := strings.ReplaceAll((&url.URL{Path: "/" + key}).EscapedPath(), "+", "%2B")
	return fmt.Sprintf("https://%s.s3.%s.amazonaws.com%s", p.Bucket, p.Region, path)
}

// Upload copies every audio file the IR refers to (voicemail greetings,
// mailbox names, messages and their introductions, the recording library)
// from snapshotDir into the store and sets its URL. Identical audio (same
// content hash, so same path) is uploaded once, and what has a URL is
// skipped. It returns how many objects were uploaded; after an error, cfg
// holds the URLs of those that were.
func Upload(ctx context.Context, cfg *model.Config, snapshotDir string, putter Putter, prefix string) (int, error) {
	seen := map[string]string{} // media file → url
	n := 0
	// put uploads one file unless its URL is known already.
	put := func(mediaFile string, url *string) error {
		if mediaFile == "" || *url != "" {
			return nil
		}
		if known, ok := seen[mediaFile]; ok {
			*url = known
			return nil
		}
		u, err := uploadOne(ctx, putter, snapshotDir, prefix, mediaFile)
		if err != nil {
			return err
		}
		seen[mediaFile], *url = u, u
		n++
		return nil
	}

	for i := range cfg.VoicemailGreetings {
		g := &cfg.VoicemailGreetings[i]
		if err := put(g.MediaFile, &g.MigratedURL); err != nil {
			return n, err
		}
	}
	for i := range cfg.Voicemails {
		box := &cfg.Voicemails[i]
		if err := put(box.NameFile, &box.NameURL); err != nil {
			return n, err
		}
		for j := range box.Messages {
			m := &box.Messages[j]
			if err := put(m.MediaFile, &m.MigratedURL); err != nil {
				return n, err
			}
			if err := put(m.IntroFile, &m.IntroURL); err != nil {
				return n, err
			}
		}
	}
	for i := range cfg.Recordings {
		r := &cfg.Recordings[i]
		if err := put(r.MediaFile, &r.MigratedURL); err != nil {
			return n, err
		}
	}
	return n, nil
}

// UploadRecordings uploads the recording library from a copy of FusionPBX's
// recordings directory (<dir>/<domain>/<file>), where it is unless the
// database holds the audio. What has a URL is skipped. It returns how many
// files were uploaded and the ones dir does not have.
func UploadRecordings(ctx context.Context, cfg *model.Config, dir string, putter Putter, prefix string) (int, []string, error) {
	t, err := openTree(ctx, dir, putter, path.Join(prefix, "recordings"))
	if err != nil {
		return 0, nil, err
	}
	defer t.close()
	domains := domainNames(cfg)
	for i := range cfg.Recordings {
		r := &cfg.Recordings[i]
		if r.Filename == "" {
			continue
		}
		if err := t.put(&r.MigratedURL, true, path.Join(domains[r.DomainUUID], r.Filename)); err != nil {
			return t.uploaded, t.missing, err
		}
	}
	return t.uploaded, t.missing, nil
}

// UploadVoicemail does the same for greetings, messages, their introductions
// and mailbox names, from a copy of FusionPBX's voicemail directory
// (<dir>/<domain>/<mailbox>/<file>, or below default/ in it). Introductions
// and names are optional: missing ones are not returned.
func UploadVoicemail(ctx context.Context, cfg *model.Config, dir string, putter Putter, prefix string) (int, []string, error) {
	if inner := filepath.Join(dir, "default"); isDir(inner) {
		dir = inner
	}
	t, err := openTree(ctx, dir, putter, path.Join(prefix, "voicemail"))
	if err != nil {
		return 0, nil, err
	}
	defer t.close()
	domains := domainNames(cfg)
	// Each file is a WAV or an MP3, as voicemail/message_type was then. An
	// uploaded greeting can be an OGG too, and the database has its name.
	put := func(url *string, required bool, box string, names ...string) error {
		var files []string
		for _, name := range names {
			files = append(files, path.Join(box, name+".wav"), path.Join(box, name+".mp3"))
		}
		return t.put(url, required, files...)
	}
	for i := range cfg.VoicemailGreetings {
		g := &cfg.VoicemailGreetings[i]
		box := path.Join(domains[g.DomainUUID], g.Mailbox)
		var files []string
		if g.Filename != "" {
			base := path.Base(filepath.ToSlash(g.Filename))
			// A standard greeting_<id>.<ext> name is resolved below in the
			// format preference play_greeting.lua uses; only legacy or
			// non-standard filenames are taken as given.
			if !strings.HasPrefix(base, "greeting_"+g.GreetingID+".") {
				files = append(files, path.Join(box, base))
			}
		}
		// play_greeting.lua tests .mp3 then .ogg over its wav default, so .ogg
		// wins when several formats of one greeting are present.
		for _, ext := range []string{".ogg", ".mp3", ".wav"} {
			files = append(files, path.Join(box, "greeting_"+g.GreetingID+ext))
		}
		if err := t.put(&g.MigratedURL, true, files...); err != nil {
			return t.uploaded, t.missing, err
		}
	}
	for i := range cfg.Voicemails {
		box := &cfg.Voicemails[i]
		dir := path.Join(domains[box.DomainUUID], box.Extension)
		err := put(&box.NameURL, false, dir, "recorded_name")
		for j := range box.Messages {
			m := &box.Messages[j]
			err = errors.Join(err, put(&m.MigratedURL, true, dir, "msg_"+m.UUID),
				put(&m.IntroURL, false, dir, "intro_"+m.UUID, "intro_msg_"+m.UUID))
			if err != nil {
				break
			}
		}
		if err != nil {
			return t.uploaded, t.missing, err
		}
	}
	return t.uploaded, t.missing, nil
}

func domainNames(cfg *model.Config) map[string]string {
	names := map[string]string{}
	for _, d := range cfg.Domains {
		names[d.UUID] = d.Name
	}
	return names
}

func isDir(name string) bool {
	info, err := os.Stat(name)
	return err == nil && info.IsDir()
}

// tree uploads files of one directory. The names come from the database, so
// none may lead out of it.
type tree struct {
	ctx      context.Context
	root     *os.Root
	putter   Putter
	prefix   string
	uploaded int
	missing  []string
}

func openTree(ctx context.Context, dir string, putter Putter, prefix string) (*tree, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("media: %w", err)
	}
	return &tree{ctx: ctx, root: root, putter: putter, prefix: prefix}, nil
}

func (t *tree) close() { _ = t.root.Close() }

// put uploads the first of names that exists, unless url is known already.
func (t *tree) put(url *string, required bool, names ...string) error {
	if *url != "" {
		return nil
	}
	for _, name := range names {
		f, err := t.root.Open(filepath.FromSlash(name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("media: %w", err)
		}
		u, err := t.putter.Put(t.ctx, path.Join(t.prefix, name), f, contentType(name))
		_ = f.Close()
		if err != nil {
			return err
		}
		*url = u
		t.uploaded++
		return nil
	}
	if required {
		t.missing = append(t.missing, names[0])
	}
	return nil
}

func uploadOne(ctx context.Context, putter Putter, snapshotDir, prefix, mediaFile string) (string, error) {
	path := filepath.Join(snapshotDir, filepath.FromSlash(mediaFile))
	f, err := os.Open(path) // #nosec G304 -- mediaFile is an IR media reference, not user argv
	if err != nil {
		return "", fmt.Errorf("media: open %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	key := filepath.ToSlash(filepath.Join(prefix, mediaFile))
	return putter.Put(ctx, key, f, contentType(mediaFile))
}

func contentType(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".wav":
		return "audio/wav"
	case ".mp3":
		return "audio/mpeg"
	case ".ogg":
		return "audio/ogg"
	default:
		return "application/octet-stream"
	}
}
