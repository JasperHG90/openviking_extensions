// Package update moves ovsq to a newer release: it finds the newest
// ov-sync-queue-v* release on GitHub, downloads the archive for this
// machine, checks it against the release's SHA256SUMS, and replaces the
// running binary through a rename, so it is never left half written.
package update

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// TagPrefix starts every ovsq release tag.
const TagPrefix = "ov-sync-queue-v"

// Updater talks to GitHub. Tests point the URLs at a fake.
type Updater struct {
	// API lists releases: https://api.github.com/repos/OWNER/REPO/releases.
	API string
	// Download is where release assets live:
	// https://github.com/OWNER/REPO/releases/download.
	Download string
	HTTP     *http.Client
}

// GitHub is the Updater for the real repository.
func GitHub() *Updater {
	const repo = "JasperHG90/openviking_extensions"
	return &Updater{
		API:      "https://api.github.com/repos/" + repo + "/releases?per_page=100",
		Download: "https://github.com/" + repo + "/releases/download",
		HTTP:     http.DefaultClient,
	}
}

// HTTPError is a reply other than 200.
type HTTPError struct {
	URL    string
	Status string
	// RateLimited means GitHub's limit for this client is used up: 60
	// requests an hour without a token.
	RateLimited bool
}

func (e *HTTPError) Error() string {
	if e.RateLimited {
		return fmt.Sprintf("GET %s: %s: GitHub's rate limit is used up", e.URL, e.Status)
	}
	return fmt.Sprintf("GET %s: %s", e.URL, e.Status)
}

func (u *Updater) get(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	// A token lifts the API's limit from 60 requests an hour to 5000.
	if tok := os.Getenv("GITHUB_TOKEN"); tok != "" && strings.HasPrefix(url, "https://api.github.com/") {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := u.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		limited := resp.StatusCode == http.StatusTooManyRequests ||
			(resp.StatusCode == http.StatusForbidden && resp.Header.Get("X-RateLimit-Remaining") == "0")
		return nil, &HTTPError{URL: url, Status: resp.Status, RateLimited: limited}
	}
	return readAtMost(resp.Body, 64<<20)
}

// readAtMost reads r, failing rather than truncating past limit bytes.
func readAtMost(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("larger than %d MiB", limit>>20)
	}
	return b, nil
}

// Latest returns the newest stable ovsq version, e.g. "0.2.0". The
// repository releases several packages, so it filters by tag prefix and
// compares versions rather than trusting the API's order.
func (u *Updater) Latest(ctx context.Context) (string, error) {
	raw, err := u.get(ctx, u.API)
	if err != nil {
		return "", fmt.Errorf("listing releases: %w", err)
	}
	var releases []struct {
		Tag        string `json:"tag_name"`
		Prerelease bool   `json:"prerelease"`
		Draft      bool   `json:"draft"`
	}
	if err := json.Unmarshal(raw, &releases); err != nil {
		return "", fmt.Errorf("listing releases: %w", err)
	}
	best := ""
	for _, r := range releases {
		v, ok := strings.CutPrefix(r.Tag, TagPrefix)
		if !ok || r.Prerelease || r.Draft || parse(v) == nil {
			continue
		}
		if best == "" || Newer(v, best) {
			best = v
		}
	}
	if best == "" {
		return "", errors.New("no ov-sync-queue release found on GitHub")
	}
	return best, nil
}

// Valid reports whether v is MAJOR.MINOR.PATCH, the only shape a release
// version takes.
func Valid(v string) bool { return parse(v) != nil }

// parse reads MAJOR.MINOR.PATCH, or returns nil.
func parse(v string) []int {
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return nil
	}
	out := make([]int, 3)
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || p == "" || p[0] == '+' {
			return nil
		}
		out[i] = n
	}
	return out
}

// Newer reports whether version a is above b. A version that is not
// MAJOR.MINOR.PATCH (a source build's "dev") is below every release.
func Newer(a, b string) bool {
	pa, pb := parse(a), parse(b)
	switch {
	case pa == nil:
		return false
	case pb == nil:
		return true
	}
	for i := range 3 {
		if pa[i] != pb[i] {
			return pa[i] > pb[i]
		}
	}
	return false
}

// Asset is the archive name for a version and platform.
func Asset(version, goos, goarch string) string {
	return fmt.Sprintf("ovsq-%s-%s-%s.tar.gz", version, goos, goarch)
}

// Install downloads version for goos/goarch, checks its checksum, and
// replaces the binary at exe with the one inside.
func (u *Updater) Install(ctx context.Context, version, goos, goarch, exe string) error {
	asset := Asset(version, goos, goarch)
	base := u.Download + "/" + TagPrefix + version + "/"
	archive, err := u.get(ctx, base+asset)
	if err != nil {
		return fmt.Errorf("downloading %s: %w", asset, err)
	}
	sums, err := u.get(ctx, base+"SHA256SUMS")
	if err != nil {
		return fmt.Errorf("downloading SHA256SUMS: %w", err)
	}
	want := checksumFor(sums, asset)
	if want == "" {
		return fmt.Errorf("SHA256SUMS lists no %s", asset)
	}
	sum := sha256.Sum256(archive)
	if got := hex.EncodeToString(sum[:]); got != want {
		return fmt.Errorf("checksum mismatch for %s: got %s, want %s", asset, got, want)
	}
	bin, err := extract(archive, "ovsq")
	if err != nil {
		return fmt.Errorf("unpacking %s: %w", asset, err)
	}
	return replace(exe, bin)
}

// checksumFor finds asset's line in a sha256sum listing.
func checksumFor(sums []byte, asset string) string {
	sc := bufio.NewScanner(bytes.NewReader(sums))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) == 2 && strings.TrimPrefix(fields[1], "./") == asset {
			return fields[0]
		}
	}
	return ""
}

func extract(archive []byte, name string) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil, fmt.Errorf("no %s in the archive", name)
		}
		if err != nil {
			return nil, err
		}
		if filepath.Base(h.Name) == name && h.Typeflag == tar.TypeReg {
			return readAtMost(tr, 256<<20)
		}
	}
}

// replace writes bin next to exe and renames it over exe. A rename within
// one folder is atomic, and replacing a running binary this way is safe on
// macOS and Linux: the running process keeps the old file open.
func replace(exe string, bin []byte) error {
	dir := filepath.Dir(exe)
	tmp, err := os.CreateTemp(dir, ".ovsq-update-*")
	if err != nil {
		return fmt.Errorf("writing to %s: %w", dir, err)
	}
	defer os.Remove(tmp.Name()) // a no-op once renamed
	if _, err := tmp.Write(bin); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o755); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), exe)
}
