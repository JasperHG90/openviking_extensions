// Package syncer mirrors selected files into one prefix of a bucket, using a
// manifest, the way the openviking-sync CI action does.
//
// The manifest, <prefix>/_state/ovsq-<source>.json, maps each synced path
// (relative to the prefix, subdir included) to its sha256. A run uploads files
// whose hash differs from it and, with Delete, removes keys it lists whose file
// is gone, so the credential never needs to list the bucket. It writes the
// manifest as the bucket now stands: a failed upload keeps its old entry and a
// failed delete keeps its entry, so the next run retries exactly those.
// Uploads go in batches, and the manifest is written after every batch, so a
// run killed partway keeps its progress.
package syncer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/JasperHG90/openviking_extensions/packages/ov-sync-queue/internal/config"
	"github.com/JasperHG90/openviking_extensions/packages/ov-sync-queue/internal/scan"
	"github.com/JasperHG90/openviking_extensions/packages/ov-sync-queue/internal/state"
	"github.com/JasperHG90/openviking_extensions/packages/ov-sync-queue/internal/ui"
)

// MaxFileSize is the largest file ovsq uploads. minio-go switches to a
// multipart upload above 16 MiB, which was never tried against SeaweedFS
// (spike ov-sync-go/1), and OpenViking refuses files over 8 MB anyway.
const MaxFileSize = 16 << 20

// ErrSharedManifest means another folder writes the same manifest.
var ErrSharedManifest = errors.New("this manifest holds another folder's files")

// ErrNotFound is what Store.Get returns for a missing key.
var ErrNotFound = errors.New("key not found")

// Store is the three calls the CI credential allows: get, put and delete one
// key. There is no list.
type Store interface {
	Get(ctx context.Context, key string) ([]byte, error)
	Put(ctx context.Context, key string, body []byte) error
	Delete(ctx context.Context, key string) error
}

// Manifest maps a manifest path to its sha256.
type Manifest map[string]string

// Upload is one file to send.
type Upload struct {
	Rel          string // relative to the root
	ManifestPath string // relative to the prefix
	SHA256       string // as hashed during the scan
	New          bool   // not in the manifest yet; else its file changed
}

// Plan is what a run would do.
type Plan struct {
	Uploads   []Upload
	Deletes   []string // manifest paths whose file is gone
	Skipped   []string // root-relative paths over MaxFileSize
	Failed    []string // root-relative paths that could not be hashed
	Unchanged int
	Old       Manifest
	selected  map[string]bool // root-relative paths the scan found
}

// Engine holds what a sync needs.
type Engine struct {
	Root  string
	Cfg   config.Config
	Store Store
	Cache *state.Cache
	Hash  state.Hasher
	Out   io.Writer
	// BatchSize is how many uploads go between manifest checkpoints.
	BatchSize int
	// Workers is how many requests run at once.
	Workers int
	// UI prints the output; nil prints plain lines to Out.
	UI *ui.Printer
}

func (e *Engine) ui() *ui.Printer {
	if e.UI == nil {
		e.UI = ui.Plain(e.Out)
	}
	return e.UI
}

// ReadManifest returns the manifest, or an empty one when it does not exist.
func ReadManifest(ctx context.Context, s Store, key string) (Manifest, error) {
	raw, err := s.Get(ctx, key)
	if errors.Is(err, ErrNotFound) {
		return Manifest{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", key, err)
	}
	m := Manifest{}
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("%s is not a path-to-sha256 JSON object: %w", key, err)
	}
	return m, nil
}

// EncodeManifest writes m the way the CI action does: sorted keys, one-space
// indent, trailing newline.
func EncodeManifest(m Manifest) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	_ = enc.Encode(m) // a map of strings always encodes
	return buf.Bytes()
}

// Prepare scans the root and compares it with the manifest, saying what it
// is doing as it goes: a big folder takes a while to hash the first time.
func (e *Engine) Prepare(ctx context.Context) (*Plan, error) {
	e.ui().Step("Scanning the folder...")
	files, err := scan.Select(e.Root, e.Cfg.Sync)
	if err != nil {
		return nil, err
	}
	var total int64
	for _, f := range files {
		total += f.Size
	}
	e.ui().Step("Found %s matching the config (%s).", plural(len(files), "file"), humanBytes(total))
	key := e.Cfg.ManifestKey()
	e.ui().Step("Reading the manifest %s/%s...", e.Cfg.Target.Bucket, key)
	old, err := ReadManifest(ctx, e.Store, key)
	if err != nil {
		return nil, err
	}
	// With a subdir, everything this folder ever synced sits under it. An
	// entry elsewhere means another folder writes this manifest too, and
	// --delete would remove its files.
	if sub := e.Cfg.Target.Subdir; sub != "" {
		for mp := range old {
			if !strings.HasPrefix(mp, sub+"/") {
				return nil, fmt.Errorf("%w: %s lists %s, outside subdir %s; give this folder its own target.source",
					ErrSharedManifest, key, mp, sub)
			}
		}
	}
	if len(old) == 0 {
		e.ui().Step("No files synced from this folder yet.")
	} else {
		e.ui().Step("The manifest lists %s synced earlier.", plural(len(old), "file"))
	}
	progress := e.hashProgress(len(files))
	e.ui().StartBar("Checking", len(files))
	p := &Plan{Old: old, selected: map[string]bool{}}
	keep := map[string]bool{} // manifest paths that must not be deleted
	for i, f := range files {
		progress(i)
		e.ui().Tick(f.Rel)
		p.selected[f.Rel] = true
		mp := e.Cfg.ManifestPath(f.Rel)
		keep[mp] = true
		if f.Size > MaxFileSize {
			p.Skipped = append(p.Skipped, f.Rel)
			continue
		}
		sum, err := e.Cache.Hash(f.Rel, filepath.Join(e.Root, filepath.FromSlash(f.Rel)), f.Size, f.ModTime, e.Hash)
		if err != nil {
			p.Failed = append(p.Failed, f.Rel)
			continue
		}
		if old[mp] == sum {
			p.Unchanged++
			continue
		}
		_, known := old[mp]
		p.Uploads = append(p.Uploads, Upload{Rel: f.Rel, ManifestPath: mp, SHA256: sum, New: !known})
	}
	progress(len(files))
	e.ui().EndBar()
	for mp := range old {
		if !keep[mp] {
			p.Deletes = append(p.Deletes, mp)
		}
	}
	sort.Strings(p.Deletes)
	return p, nil
}

// hashProgress returns a func to call with the number of files checked so
// far. It prints a line at each tenth, for a log; on a terminal the bar
// shows progress instead and it prints nothing.
func (e *Engine) hashProgress(n int) func(done int) {
	if n == 0 || e.ui().Live() {
		return func(int) {}
	}
	nextTenth := 1
	return func(done int) {
		if done == n || done*10 >= nextTenth*n {
			e.ui().Step("Checking files: %d/%d", done, n)
			for done*10 >= nextTenth*n {
				nextTenth++
			}
		}
	}
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}

// counts splits the uploads into new and changed files.
func (p *Plan) counts() (added, changed int) {
	for _, u := range p.Uploads {
		if u.New {
			added++
		} else {
			changed++
		}
	}
	return added, changed
}

// Report prints what a plan would do as counts, without doing it. Diff
// lists the files.
func (e *Engine) Report(p *Plan) {
	added, changed := p.counts()
	if added+changed+len(p.Deletes) > 0 {
		e.ui().Step("%d new, %d changed, %d gone. Run ovsq diff to list them.", added, changed, len(p.Deletes))
	}
	e.reportSkips(p)
	e.ui().Summary(fmt.Sprintf("%d to upload, %d to delete, %d unchanged", len(p.Uploads), len(p.Deletes), p.Unchanged), len(p.Failed) > 0)
}

// Diff lists every file that differs from the manifest: new, changed, and
// gone from the folder (which only `run --delete` removes).
func (e *Engine) Diff(p *Plan) {
	for _, u := range p.Uploads {
		if u.New {
			e.ui().Add("new", e.Cfg.ObjectKey(u.ManifestPath))
		} else {
			e.ui().Change("changed", e.Cfg.ObjectKey(u.ManifestPath))
		}
	}
	for _, mp := range p.Deletes {
		e.ui().Remove("gone", e.Cfg.ObjectKey(mp))
	}
	e.reportSkips(p)
	added, changed := p.counts()
	e.ui().Summary(fmt.Sprintf("%d new, %d changed, %d gone, %d unchanged", added, changed, len(p.Deletes), p.Unchanged), len(p.Failed) > 0)
}

func (e *Engine) reportSkips(p *Plan) {
	for _, rel := range p.Skipped {
		e.ui().Warn("skipped %s: over the %d MiB limit", rel, MaxFileSize>>20)
	}
	for _, rel := range p.Failed {
		e.ui().Fail("could not read %s", rel)
	}
}

// Result counts what a run did.
type Result struct {
	Uploaded, Deleted, Failed int
	// LastErr is the last per-file error, so the caller can say what to do.
	LastErr error
}

// Run carries out a plan. With del, it removes keys whose file is gone;
// without it, it only reports them. Per-file and manifest failures are
// counted in Result.Failed; any failure means the run should exit non-zero.
func (e *Engine) Run(ctx context.Context, p *Plan, del bool) Result {
	key := e.Cfg.ManifestKey()
	// Manifest writes ignore cancellation: after Ctrl-C the manifest must
	// still record the uploads that finished.
	keepCtx := context.WithoutCancel(ctx)
	cur := maps.Clone(p.Old)
	res := Result{Failed: len(p.Failed)}
	e.reportSkips(p)
	if len(p.Uploads) > 0 && !e.ui().Live() {
		e.ui().Step("Uploading %s...", plural(len(p.Uploads), "file"))
	}

	e.ui().StartBar("Uploading", len(p.Uploads))
	batch := max(e.BatchSize, 1)
	for start := 0; start < len(p.Uploads); start += batch {
		end := min(start+batch, len(p.Uploads))
		for _, r := range e.uploadBatch(ctx, p.Uploads[start:end]) {
			if r.err != nil {
				res.Failed++
				res.LastErr = r.err
				e.ui().Fail("upload of %s failed: %v", r.up.Rel, r.err)
				continue
			}
			cur[r.up.ManifestPath] = r.sha
			res.Uploaded++
			if !e.ui().Barred() {
				e.ui().Add("uploaded", e.Cfg.ObjectKey(r.up.ManifestPath))
			}
		}
		if end < len(p.Uploads) {
			if err := e.Store.Put(keepCtx, key, EncodeManifest(cur)); err != nil {
				e.ui().Fail("writing the manifest checkpoint failed: %v", err)
			}
		}
	}

	e.ui().EndBar()

	if del && len(p.selected) == 0 && len(p.Deletes) > 0 {
		// An empty scan against a non-empty manifest is far likelier a wrong
		// folder or config than a folder emptied on purpose.
		res.Failed++
		e.ui().Fail("no files selected, so --delete would remove all %d synced keys; refusing. Check the folder and sync.include_folders.", len(p.Deletes))
		del = false
	}
	if del {
		e.ui().StartBar("Deleting", len(p.Deletes))
		for _, r := range e.deleteAll(ctx, p.Deletes) {
			if r.err != nil {
				res.Failed++
				res.LastErr = r.err
				e.ui().Fail("delete of %s failed: %v", e.Cfg.ObjectKey(r.mp), r.err)
				continue
			}
			delete(cur, r.mp)
			res.Deleted++
			if !e.ui().Barred() {
				e.ui().Remove("deleted", e.Cfg.ObjectKey(r.mp))
			}
		}
		e.ui().EndBar()
	} else if len(p.Deletes) > 0 {
		e.ui().Warn("Gone from the folder: %d still in the bucket. Re-run with --delete to remove them.", len(p.Deletes))
	}

	if !maps.Equal(cur, p.Old) {
		if err := e.Store.Put(keepCtx, key, EncodeManifest(cur)); err != nil {
			res.Failed++
			res.LastErr = err
			e.ui().Fail("writing the manifest failed: %v", err)
		}
	}
	if err := e.Cache.Save(p.selected); err != nil {
		e.ui().Warn("warning: saving the local cache failed: %v", err)
	}
	// Last, so it counts a failed manifest write too.
	e.ui().Summary(fmt.Sprintf("%d uploaded, %d deleted, %d failed", res.Uploaded, res.Deleted, res.Failed), res.Failed > 0)
	return res
}

type uploadResult struct {
	up  Upload
	sha string
	err error
}

// uploadBatch sends ups with up to Workers at once, in input order.
func (e *Engine) uploadBatch(ctx context.Context, ups []Upload) []uploadResult {
	out := make([]uploadResult, len(ups))
	e.parallel(len(ups), func(i int) {
		u := ups[i]
		out[i].up = u
		defer e.ui().Tick(u.Rel)
		body, err := os.ReadFile(filepath.Join(e.Root, filepath.FromSlash(u.Rel)))
		if err != nil {
			out[i].err = err
			return
		}
		if len(body) > MaxFileSize {
			out[i].err = fmt.Errorf("grew past the %d MiB limit during the run", MaxFileSize>>20)
			return
		}
		// Record the hash of the bytes actually sent: a file edited since the
		// scan must not be recorded with its old hash.
		sum := sha256.Sum256(body)
		out[i].sha = hex.EncodeToString(sum[:])
		out[i].err = e.Store.Put(ctx, e.Cfg.ObjectKey(u.ManifestPath), body)
	})
	return out
}

type deleteResult struct {
	mp  string
	err error
}

func (e *Engine) deleteAll(ctx context.Context, mps []string) []deleteResult {
	out := make([]deleteResult, len(mps))
	e.parallel(len(mps), func(i int) {
		out[i] = deleteResult{mp: mps[i], err: e.Store.Delete(ctx, e.Cfg.ObjectKey(mps[i]))}
		e.ui().Tick(mps[i])
	})
	return out
}

func (e *Engine) parallel(n int, fn func(i int)) {
	sem := make(chan struct{}, max(e.Workers, 1))
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			fn(i)
		}()
	}
	wg.Wait()
}
