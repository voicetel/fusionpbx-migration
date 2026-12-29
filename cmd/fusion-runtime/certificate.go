package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"log"
	"sync"
	"time"
)

// certInterval is how often the certificate files are read again.
const certInterval = time.Minute

// certificate serves --tls-cert and --tls-key and takes over a renewed pair
// without a restart: ACME clients replace the files every few weeks.
type certificate struct {
	certFile, keyFile string

	mu      sync.Mutex
	current *tls.Certificate
	problem string // why the files could not be used last time, "" if they could
}

func newCertificate(certFile, keyFile string) (*certificate, error) {
	c := &certificate{certFile: certFile, keyFile: keyFile}
	pair, err := c.read()
	if err != nil {
		return nil, err
	}
	c.current = pair
	return c, nil
}

func (c *certificate) read() (*tls.Certificate, error) {
	pair, err := tls.LoadX509KeyPair(c.certFile, c.keyFile)
	if err != nil {
		return nil, fmt.Errorf("--tls-cert/--tls-key: %w", err)
	}
	return &pair, nil
}

// refresh reads the files again. A pair that cannot be used, as when only one
// of the two files has been replaced yet, leaves the current one in place; the
// same problem is logged once.
func (c *certificate) refresh() {
	c.mu.Lock()
	defer c.mu.Unlock()
	pair, err := c.read()
	if err != nil {
		if problem := err.Error(); problem != c.problem {
			c.problem = problem
			log.Printf("fusion-runtime: keeping the current TLS certificate: %s", logSafe(problem)) // #nosec G706 -- CR/LF-escaped via logSafe
		}
		return
	}
	c.problem = ""
	if sameChain(c.current, pair) {
		return
	}
	c.current = pair
	log.Printf("fusion-runtime: new TLS certificate loaded, valid until %s", pair.Leaf.NotAfter.UTC().Format(time.RFC3339))
}

func sameChain(a, b *tls.Certificate) bool {
	if len(a.Certificate) != len(b.Certificate) {
		return false
	}
	for i := range a.Certificate {
		if !bytes.Equal(a.Certificate[i], b.Certificate[i]) {
			return false
		}
	}
	return true
}

// watch refreshes the certificate until ctx ends.
func (c *certificate) watch(ctx context.Context) {
	t := time.NewTicker(certInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.refresh()
		}
	}
}

// config is the server's TLS configuration: every new connection gets the
// current certificate.
func (c *certificate) config() *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			c.mu.Lock()
			defer c.mu.Unlock()
			return c.current, nil
		},
	}
}
