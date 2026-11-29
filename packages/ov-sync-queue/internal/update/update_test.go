package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func archive(t *testing.T, body string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	if err := tw.WriteHeader(&tar.Header{Name: "ovsq", Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	zw.Close()
	return buf.Bytes()
}

// fake serves a release list and one release's assets.
func fake(t *testing.T, releases string, assets map[string][]byte) *Updater {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/releases" {
			fmt.Fprint(w, releases)
			return
		}
		body, ok := assets[strings.TrimPrefix(r.URL.Path, "/download/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return &Updater{API: srv.URL + "/releases", Download: srv.URL + "/download", HTTP: srv.Client()}
}

func TestLatestPicksTheHighestStableOvsqTag(t *testing.T) {
	u := fake(t, `[
		{"tag_name": "ov-sync-queue-v0.10.0", "prerelease": false},
		{"tag_name": "ov-sync-queue-v0.9.0", "prerelease": false},
		{"tag_name": "ov-sync-queue-v1.0.0", "prerelease": true},
		{"tag_name": "ovx-v9.0.0", "prerelease": false},
		{"tag_name": "ov-sync-queue-vbad", "prerelease": false}
	]`, nil)
	got, err := u.Latest(context.Background())
	if err != nil || got != "0.10.0" {
		t.Fatalf("got %q, %v; want 0.10.0", got, err)
	}
}

func TestNewer(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"0.2.0", "0.1.0", true}, {"0.10.0", "0.9.9", true}, {"1.0.0", "0.99.0", true},
		{"0.1.0", "0.1.0", false}, {"0.1.0", "0.2.0", false},
		{"0.1.0", "dev", true}, {"dev", "0.1.0", false},
	}
	for _, c := range cases {
		if got := Newer(c.a, c.b); got != c.want {
			t.Errorf("Newer(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestInstallReplacesTheBinary(t *testing.T) {
	arc := archive(t, "new binary")
	sum := sha256.Sum256(arc)
	asset := Asset("0.2.0", "darwin", "arm64")
	u := fake(t, "[]", map[string][]byte{
		TagPrefix + "0.2.0/" + asset:   arc,
		TagPrefix + "0.2.0/SHA256SUMS": []byte(hex.EncodeToString(sum[:]) + "  " + asset + "\n"),
	})
	exe := filepath.Join(t.TempDir(), "ovsq")
	if err := os.WriteFile(exe, []byte("old binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := u.Install(context.Background(), "0.2.0", "darwin", "arm64", exe); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(exe)
	if string(got) != "new binary" {
		t.Fatalf("binary is %q", got)
	}
	if st, _ := os.Stat(exe); st.Mode().Perm() != 0o755 {
		t.Fatalf("mode %v", st.Mode())
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(exe), ".ovsq-update-*")); len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
}

func TestInstallRefusesABadChecksum(t *testing.T) {
	asset := Asset("0.2.0", "linux", "amd64")
	u := fake(t, "[]", map[string][]byte{
		TagPrefix + "0.2.0/" + asset:   archive(t, "tampered"),
		TagPrefix + "0.2.0/SHA256SUMS": []byte(strings.Repeat("0", 64) + "  ./" + asset + "\n"),
	})
	exe := filepath.Join(t.TempDir(), "ovsq")
	if err := os.WriteFile(exe, []byte("old binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	err := u.Install(context.Background(), "0.2.0", "linux", "amd64", exe)
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("want a checksum mismatch, got %v", err)
	}
	if got, _ := os.ReadFile(exe); string(got) != "old binary" {
		t.Fatalf("the old binary was touched: %q", got)
	}
}

func TestInstallSaysWhenThePlatformIsMissing(t *testing.T) {
	u := fake(t, "[]", map[string][]byte{})
	err := u.Install(context.Background(), "0.2.0", "windows", "amd64", filepath.Join(t.TempDir(), "ovsq"))
	if err == nil || !strings.Contains(err.Error(), "ovsq-0.2.0-windows-amd64.tar.gz") {
		t.Fatalf("got %v", err)
	}
}
