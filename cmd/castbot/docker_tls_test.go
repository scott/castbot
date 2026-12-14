package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/scott/castbot/internal/config"
	"github.com/scott/castbot/internal/store"
	"github.com/scott/castbot/internal/web"
)

func TestEnsureDockerTLSGenerateReuseAndSANReissue(t *testing.T) {
	caDir := filepath.Join(t.TempDir(), "docker-ca")
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	b1, err := ensureDockerTLS(caDir, "host.docker.internal", func() time.Time { return now })
	if err != nil {
		t.Fatalf("first ensureDockerTLS: %v", err)
	}

	// Verify file permissions: private keys 0600, public certs 0644.
	for _, tc := range []struct {
		path string
		want os.FileMode
	}{
		{filepath.Join(caDir, "ca.pem"), 0o644},
		{filepath.Join(caDir, "ca-key.pem"), 0o600},
		{filepath.Join(caDir, "server.pem"), 0o644},
		{filepath.Join(caDir, "server-key.pem"), 0o600},
	} {
		fi, err := os.Stat(tc.path)
		if err != nil {
			t.Fatalf("stat %s: %v", tc.path, err)
		}
		if got := fi.Mode().Perm(); got != tc.want {
			t.Fatalf("%s perm = %o, want %o", filepath.Base(tc.path), got, tc.want)
		}
	}

	ca1, err := os.ReadFile(b1.CACertPath)
	if err != nil {
		t.Fatal(err)
	}
	srv1, err := os.ReadFile(b1.ServerCertPath)
	if err != nil {
		t.Fatal(err)
	}

	// Second call with same host reuses both CA and server cert.
	b2, err := ensureDockerTLS(caDir, "host.docker.internal", func() time.Time { return now.Add(24 * time.Hour) })
	if err != nil {
		t.Fatalf("second ensureDockerTLS: %v", err)
	}
	ca2, err := os.ReadFile(b2.CACertPath)
	if err != nil {
		t.Fatal(err)
	}
	srv2, err := os.ReadFile(b2.ServerCertPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(ca1, ca2) {
		t.Fatal("CA cert changed across restart")
	}
	if !bytes.Equal(srv1, srv2) {
		t.Fatal("server cert changed unnecessarily across restart")
	}

	// Changing hostAddr re-issues server cert signed by the SAME persisted CA.
	b3, err := ensureDockerTLS(caDir, "172.17.0.1", func() time.Time { return now.Add(48 * time.Hour) })
	if err != nil {
		t.Fatalf("third ensureDockerTLS: %v", err)
	}
	ca3, err := os.ReadFile(b3.CACertPath)
	if err != nil {
		t.Fatal(err)
	}
	srv3, err := os.ReadFile(b3.ServerCertPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(ca1, ca3) {
		t.Fatal("CA cert changed when only server SAN changed")
	}
	if bytes.Equal(srv1, srv3) {
		t.Fatal("server cert was not re-issued for new SAN")
	}
	leaf3, err := x509.ParseCertificate(b3.ServerCert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca1) {
		t.Fatal("failed to parse persisted CA PEM")
	}
	for _, host := range []string{"host.docker.internal", "localhost", "127.0.0.1", "::1", "172.17.0.1"} {
		if _, err := leaf3.Verify(x509.VerifyOptions{
			Roots:       pool,
			DNSName:     host,
			CurrentTime: now.Add(48 * time.Hour),
			KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}); err != nil {
			t.Fatalf("re-issued server cert did not verify for %s against original CA: %v", host, err)
		}
	}

	// Near-expiry server cert is renewed using the SAME CA.
	nearExpiry := now.AddDate(dockerServerValidYears, 0, -10)
	b4, err := ensureDockerTLS(caDir, "172.17.0.1", func() time.Time { return nearExpiry })
	if err != nil {
		t.Fatalf("renewal ensureDockerTLS: %v", err)
	}
	ca4, err := os.ReadFile(b4.CACertPath)
	if err != nil {
		t.Fatal(err)
	}
	srv4, err := os.ReadFile(b4.ServerCertPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(ca1, ca4) {
		t.Fatal("CA cert changed during server cert renewal")
	}
	if bytes.Equal(srv3, srv4) {
		t.Fatal("near-expiry server cert was not renewed")
	}
}

func TestAttachHostDockerTLSAndCastletIsolation(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "castbot.db")
	st, err := store.Open(dbPath, store.Options{SecretsKey: bytes.Repeat([]byte{0x42}, 32)})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	app := web.New(st, bytes.Repeat([]byte{0x24}, 32), nil)
	defer app.Close()

	// Docker mode without image keeps machine host off without error.
	stopEmpty, err := attachHost(app, config.Config{
		DBPath:            dbPath,
		HostBackend:       "docker",
		DockerControlAddr: "127.0.0.1:0",
		DockerHostAddr:    "127.0.0.1",
	})
	if err != nil {
		t.Fatalf("attachHost without image: %v", err)
	}
	stopEmpty(context.Background())

	// Docker mode with image and no DO token / no PublicURL starts the internal TLS listener.
	stopHost, err := attachHost(app, config.Config{
		DBPath:            dbPath,
		HostBackend:       "docker",
		Image:             "castbot-runtime:local",
		DockerSocket:      "/var/run/docker.sock",
		DockerNetwork:     "castbot-agents",
		DockerControlAddr: "127.0.0.1:0",
		DockerPauseMode:   "stop",
		DockerHostAddr:    "127.0.0.1",
	})
	if err != nil {
		t.Fatalf("attachHost docker: %v", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		stopHost(ctx)
	}()

	caPath := filepath.Join(dir, "docker-ca", "ca.pem")
	caPEM, err := os.ReadFile(caPath)
	if err != nil {
		t.Fatalf("read generated ca.pem: %v", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		t.Fatal("ca.pem did not parse")
	}

	// Start a second listener with the same generated cert to test real TLS client verification
	// with ONLY ca.pem (just like castlet does with CASTBOT_CA_FILE).
	bundle, err := ensureDockerTLS(filepath.Join(dir, "docker-ca"), "127.0.0.1", time.Now)
	if err != nil {
		t.Fatal(err)
	}
	port, stopTLS, err := startCastletTLS("127.0.0.1:0", bundle.ServerCert, app.CastletHandler())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = stopTLS(ctx)
	}()

	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				MinVersion: tls.VersionTLS12,
				RootCAs:    pool,
			},
		},
	}
	base := fmt.Sprintf("https://127.0.0.1:%d", port)

	// Non-castlet routes and traversal attempts must return 404.
	for _, p := range []string{"/", "/login", "/settings", "/agents/foo", "/static/app.js", "/api/castlet/../login"} {
		resp, err := client.Get(base + p)
		if err != nil {
			t.Fatalf("GET %s over castlet TLS: %v", p, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("GET %s = %d, want 404", p, resp.StatusCode)
		}
	}

	// /api/castlet/* routes reach the castlet handler (not blocked by 404 guard).
	resp, err := client.Post(base+"/api/castlet/agents/unknown-agent/bootstrap", "application/json", bytes.NewReader([]byte(`{}`)))
	if err != nil {
		t.Fatalf("POST bootstrap over castlet TLS: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		t.Fatalf("POST /api/castlet/agents/unknown-agent/bootstrap returned 404, expected handler response")
	}
}

func TestDockerHostAddrHelpers(t *testing.T) {
	if got := dockerExtraHost("host.docker.internal"); got != "host.docker.internal:host-gateway" {
		t.Fatalf("dockerExtraHost DNS = %q", got)
	}
	if got := dockerExtraHost("172.17.0.1"); got != "none" {
		t.Fatalf("dockerExtraHost IPv4 = %q", got)
	}
	if got := dockerExtraHost("::1"); got != "none" {
		t.Fatalf("dockerExtraHost IPv6 = %q", got)
	}
	if got := dockerControlURL("host.docker.internal", 8443); got != "https://host.docker.internal:8443" {
		t.Fatalf("dockerControlURL DNS = %q", got)
	}
	if got := dockerControlURL("172.17.0.1", 9443); got != "https://172.17.0.1:9443" {
		t.Fatalf("dockerControlURL IPv4 = %q", got)
	}
	if got := dockerControlURL("::1", 8443); got != "https://[::1]:8443" {
		t.Fatalf("dockerControlURL IPv6 = %q", got)
	}
}
