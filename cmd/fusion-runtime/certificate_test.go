package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"log"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// testPair makes a self-signed certificate and its key, PEM-encoded.
func testPair(t *testing.T, name string) (certPEM, keyPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: raw})
}

func TestCertificateRenewal(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	write := func(name string, data []byte) {
		t.Helper()
		if err := os.WriteFile(name, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := newCertificate(certFile, keyFile); err == nil || !strings.Contains(err.Error(), "--tls-cert") {
		t.Fatalf("missing files: err = %v, want one that names the flag", err)
	}

	cert1, key1 := testPair(t, "first")
	cert2, key2 := testPair(t, "second")
	write(certFile, cert1)
	write(keyFile, key1)
	c, err := newCertificate(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", c.config())
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.NotFoundHandler(), ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()
	served := func() string {
		t.Helper()
		conn, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{InsecureSkipVerify: true}) // #nosec G402 -- test certificate
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		return conn.ConnectionState().PeerCertificates[0].Subject.CommonName
	}
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)

	if c.refresh(); served() != "first" || logged.Len() > 0 {
		t.Errorf("unchanged files: served %q, logged %q", served(), logged.String())
	}
	// Half-way through a renewal the two files do not belong together.
	write(certFile, cert2)
	c.refresh()
	c.refresh()
	if got := served(); got != "first" {
		t.Errorf("half-written pair: served %q, want the current one", got)
	}
	if n := strings.Count(logged.String(), "keeping the current TLS certificate"); n != 1 {
		t.Errorf("the problem was logged %d times, want once:\n%s", n, logged.String())
	}
	write(keyFile, key2)
	if c.refresh(); served() != "second" {
		t.Errorf("renewed pair: served %q, want second", served())
	}
	if !strings.Contains(logged.String(), "new TLS certificate loaded") {
		t.Errorf("the change was not logged:\n%s", logged.String())
	}
}
