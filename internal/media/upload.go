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
	path := (&url.URL{Path: "/" + key}).EscapedPath()
	return fmt.Sprintf("https://%s.s3.%s.amazonaws.com%s", p.Bucket, p.Region, path), nil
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
func UploadRecordings(ctx context.Context, cfg *model.Config, dir string, putter Putter, prefix string) (n int, missing []string, err error) {
	root, err := os.OpenRoot(dir) // file names come from the database: none may lead out of dir
	if err != nil {
		return 0, nil, fmt.Errorf("media: %w", err)
	}
	defer func() { _ = root.Close() }()
	domains := map[string]string{}
	for _, d := range cfg.Domains {
		domains[d.UUID] = d.Name
	}
	for i := range cfg.Recordings {
		r := &cfg.Recordings[i]
		if r.MigratedURL != "" || r.Filename == "" {
			continue
		}
		name := path.Join(domains[r.DomainUUID], r.Filename)
		f, err := root.Open(filepath.FromSlash(name))
		if errors.Is(err, fs.ErrNotExist) {
			missing = append(missing, name)
			continue
		}
		if err != nil {
			return n, missing, fmt.Errorf("media: %w", err)
		}
		r.MigratedURL, err = putter.Put(ctx, path.Join(prefix, "recordings", name), f, contentType(name))
		_ = f.Close()
		if err != nil {
			return n, missing, err
		}
		n++
	}
	return n, missing, nil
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
	default:
		return "application/octet-stream"
	}
}
