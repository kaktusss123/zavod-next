package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestRejectInvalidNetworkOptionsBeforeOpeningData(t *testing.T) {
	for _, args := range [][]string{
		{"serve", "--listen", "0.0.0.0:7420"},
		{"serve", "--listen", "[::]:7420"},
		{"serve", "--listen", "192.0.2.1:7420"},
		{"serve", "--peer-listen", "0.0.0.0:7444"},
		{"serve", "--peer-listen", "[::]:7444"},
		{"serve", "--peer-listen", "host:7444"},
		{"serve", "--tls-listen", "127.0.0.1:0"},
		{"serve", "--tls-cert", "unused"},
		{"serve", "--public-url", "https://example.test"},
		{"peer", "join", "--hub", "http://example.test", "--token", "dummy"},
		{"peer", "join", "--hub", "https://example.test", "--token", "dummy", "--pin", ""},
		{"peer", "invite", "--hub-url", "http://example.test", "--name", "test"},
		{"auth", "link", "--url", "http://example.test"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			dataDir := t.TempDir()
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			err := run(ctx, append(args, "--data-dir", dataDir), io.Discard, io.Discard)
			if err == nil || ctx.Err() != nil {
				t.Fatalf("expected immediate rejection, got %v", err)
			}
			if files, err := os.ReadDir(dataDir); err != nil || len(files) != 0 {
				t.Fatalf("unexpected state: %v, %v", files, err)
			}
		})
	}
}

func TestServeTLSAndLocalRecovery(t *testing.T) {
	dataDir := t.TempDir()
	opts := serveOptions{
		listen: "127.0.0.1:0", tlsListen: "127.0.0.1:0", tlsCert: filepath.Join(dataDir, "cert.pem"), tlsKey: filepath.Join(dataDir, "key.pem"),
		dataDir: dataDir, role: domain.NodeRoleLocal, name: "tls-node", trustedLAN: true,
		codexBin: "missing-codex", agyBin: "missing-agy", piBin: "missing-pi",
	}
	// Use the standard library's test CA and client with certificate verification enabled.
	fixture := httptest.NewTLSServer(http.NotFoundHandler())
	defer fixture.Close()
	cert := fixture.TLS.Certificates[0]
	key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(opts.tlsCert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(opts.tlsKey, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0600); err != nil {
		t.Fatal(err)
	}
	for _, origin := range []string{"http://example.test", "https://host/path", "https://user@host", "https://host?key", "https://host#frag"} {
		opts.publicURL = origin
		if ln, err := opts.listeners(); err == nil {
			for _, l := range ln {
				_ = l.Close()
			}
			t.Fatalf("accepted unsafe origin %q", origin)
		}
	}
	opts.publicURL = "https://example.test/"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var out bytes.Buffer
	ready := make(chan string, 1)
	done := make(chan error, 1)
	go func() { done <- serve(ctx, opts, &out, io.Discard, func(addr string) { ready <- addr }) }()
	var local string
	select {
	case addr := <-ready:
		local = "http://" + addr
	case err := <-done:
		t.Fatalf("serve: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("serve startup timed out")
	}
	_, secure, ok := strings.Cut(out.String(), "zavod listening on https://")
	if !ok {
		t.Fatalf("missing HTTPS: %s", out.String())
	}
	secure = "https://" + strings.TrimSpace(secure)
	client := fixture.Client()
	client.Timeout = 3 * time.Second
	for _, tc := range []struct{ base, mode string }{{secure, "required"}, {local, "loopback"}} {
		resp, err := client.Get(tc.base + "/api/auth/status")
		if err != nil {
			t.Fatal(err)
		}
		var status struct {
			Mode          string
			Authenticated bool
		}
		err = json.NewDecoder(resp.Body).Decode(&status)
		_ = resp.Body.Close()
		if err != nil || status.Mode != tc.mode || status.Authenticated != (tc.mode == "loopback") {
			t.Fatalf("auth on %s: %+v %v", tc.base, status, err)
		}
	}
	resp, err := client.Get(secure + "/api/nodes")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous HTTPS: %s", resp.Status)
	}
	info, err := loadRuntimeInfo(dataDir)
	if err != nil || info == nil || info.BaseURL != local {
		t.Fatalf("local runtime: %+v %v", info, err)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve shutdown timed out")
	}
}
