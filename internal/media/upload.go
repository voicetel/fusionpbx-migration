// Package media uploads extracted FusionPBX audio (voicemail messages and
// greetings) to a customer's media store and records the resulting URL in the
// IR. The audio itself never lives in the IR — ingest extracts it to files
// and this step copies those files out, so a migration can retire the source
// database without losing any recording.
package media

import (
	"context"
	"fmt"
	"io"
	"os"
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
	return fmt.Sprintf("https://%s.s3.%s.amazonaws.com/%s", p.Bucket, p.Region, key), nil
}

// Upload copies every voicemail greeting and message audio file referenced by
// the IR from snapshotDir into the store and sets its MigratedURL. Identical
// audio (same content hash, so same path) is uploaded once. Entries that
// already carry a MigratedURL are skipped. It returns how many objects were
// uploaded.
func Upload(ctx context.Context, cfg *model.Config, snapshotDir string, putter Putter, prefix string) (int, error) {
	seen := map[string]string{} // media file → url
	n := 0
	put := func(mediaFile string, setURL func(string)) error {
		if mediaFile == "" {
			return nil
		}
		if url, ok := seen[mediaFile]; ok {
			setURL(url)
			return nil
		}
		url, err := uploadOne(ctx, putter, snapshotDir, prefix, mediaFile)
		if err != nil {
			return err
		}
		seen[mediaFile] = url
		setURL(url)
		n++
		return nil
	}

	for i := range cfg.VoicemailGreetings {
		g := &cfg.VoicemailGreetings[i]
		if g.MigratedURL != "" {
			continue
		}
		if err := put(g.MediaFile, func(u string) { g.MigratedURL = u }); err != nil {
			return n, err
		}
	}
	for i := range cfg.Voicemails {
		box := &cfg.Voicemails[i]
		if box.NameFile != "" && box.NameURL == "" {
			if err := put(box.NameFile, func(u string) { box.NameURL = u }); err != nil {
				return n, err
			}
		}
		for j := range box.Messages {
			m := &box.Messages[j]
			if m.MigratedURL != "" {
				continue
			}
			if err := put(m.MediaFile, func(u string) { m.MigratedURL = u }); err != nil {
				return n, err
			}
		}
	}
	for i := range cfg.Recordings {
		r := &cfg.Recordings[i]
		if r.MigratedURL != "" {
			continue
		}
		if err := put(r.MediaFile, func(u string) { r.MigratedURL = u }); err != nil {
			return n, err
		}
	}
	return n, nil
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
