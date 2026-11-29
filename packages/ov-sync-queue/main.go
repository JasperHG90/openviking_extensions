// Command ovsq mirrors a local folder into one prefix of the ov-sync bucket.
// The bucket's webhook puts each change on a JetStream queue, and
// ov-sync-consumer writes it to OpenViking. ovsq never talks to OpenViking.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/JasperHG90/openviking_extensions/packages/ov-sync-queue/internal/config"
	"github.com/JasperHG90/openviking_extensions/packages/ov-sync-queue/internal/s3store"
	"github.com/JasperHG90/openviking_extensions/packages/ov-sync-queue/internal/scan"
	"github.com/JasperHG90/openviking_extensions/packages/ov-sync-queue/internal/state"
	"github.com/JasperHG90/openviking_extensions/packages/ov-sync-queue/internal/syncer"
	"github.com/JasperHG90/openviking_extensions/packages/ov-sync-queue/internal/ui"
	"github.com/JasperHG90/openviking_extensions/packages/ov-sync-queue/internal/update"
)

const (
	usageLine = "ovsq COMMAND [-p FOLDER] [OPTIONS]"
	intro     = `Mirror a local folder into the ov-sync bucket. ov-sync-consumer takes
each change from a queue and writes it to OpenViking.`
)

var helpSections = []ui.Section{
	{Title: "Commands", Rows: [][2]string{
		{"init", "write a starter ov-sync-queue.toml in the folder"},
		{"status", "count what the next run would do; writes nothing"},
		{"diff", "list every file that differs from the bucket's manifest: new,\nchanged, gone; writes nothing"},
		{"run", "upload what changed"},
		{"update", "replace this ovsq with the newest release; --check only says\nwhether there is one, --version V picks a release"},
		{"version", "print the version (or --version)"},
	}},
	{Title: "Options", Rows: [][2]string{
		{"-p, --path FOLDER", "the folder to sync; default: the current folder"},
		{"--delete", "run only: also remove bucket keys whose file is gone"},
		{"-h, --help", "show this help"},
	}},
	{Title: "Where files go", Rows: [][2]string{
		{"prefix", "the area of the bucket you may write, <owner>/<name>. In the lab:\nJasperHG90/local, which lands in viking://user/jasper/resources/local/"},
		{"subdir", "this folder's place under the prefix, so folders can share one"},
		{"source", "names this folder's manifest; leave it empty to use the subdir"},
	}, Text: `FOLDER/a/b.md goes to <bucket>/<prefix>/<subdir>/a/b.md. Set the keys in
FOLDER/ov-sync-queue.toml, or override one with OVSQ_<SECTION>__<KEY>.`},
	{Title: "Credentials", Text: `AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY and AWS_SESSION_TOKEN; then
MINIO_ROOT_USER and MINIO_ROOT_PASSWORD; then ~/.aws/credentials
(AWS_PROFILE). In the lab, mint 15-minute ones:
  eval "$(localstack token s3 local-ov-sync)"`},
	{Title: "Exit status", Rows: [][2]string{
		{"0", "every file synced"},
		{"1", "an upload, delete or manifest write failed (re-run to retry\nthose), the manifest could not be read, --delete was refused,\nor update could not fetch, check or write the new binary"},
		{"2", "a usage or config error, or no credentials at all"},
	}},
}

// version is stamped by the release build (-ldflags "-X main.version=1.2.3").
var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr, nil))
}

// newStore is swapped in tests.
type storeFactory func(cfg config.Config) (syncer.Store, error)

func s3Factory(cfg config.Config) (syncer.Store, error) {
	creds := s3store.Credentials()
	if err := s3store.CheckCredentials(creds); err != nil {
		return nil, err
	}
	return s3store.New(cfg.Target.Endpoint, cfg.Target.Region, cfg.Target.Bucket, creds)
}

func isNetErr(err error) bool {
	var op *net.OpError
	var dns *net.DNSError
	return errors.As(err, &op) || errors.As(err, &dns)
}

// hint says what to do about a credentials error, or "".
func hint(err error, cfg config.Config) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, syncer.ErrSharedManifest):
		return "two folders sync into one manifest. Set target.source in this folder's\n" +
			"ov-sync-queue.toml to a name no other folder on this prefix uses."
	case errors.Is(err, s3store.ErrNoCredentials):
		return "set AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY (and AWS_SESSION_TOKEN for\n" +
			"STS credentials). In the lab: eval \"$(localstack token s3 local-ov-sync)\""
	case isNetErr(err):
		return fmt.Sprintf("cannot reach %s. Are you on the lab network?", cfg.Target.Endpoint)
	case errors.Is(err, s3store.ErrDenied) && strings.Contains(err.Error(), "ExpiredToken"):
		return "the credentials have expired (the lab's last 15 minutes). Mint fresh ones:\n" +
			"eval \"$(localstack token s3 local-ov-sync)\""
	case errors.Is(err, s3store.ErrDenied):
		return fmt.Sprintf("the credentials may not touch %s/%s/, or have expired.\n"+
			"Check that target.prefix is one they are allowed under (the lab's\n"+
			"local-ov-sync role allows only JasperHG90/local; pick a folder with\n"+
			"subdir), or mint fresh ones: eval \"$(localstack token s3 local-ov-sync)\"",
			cfg.Target.Bucket, cfg.Target.Prefix)
	}
	return ""
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, newStore storeFactory) int {
	if newStore == nil {
		newStore = s3Factory
	}
	out, errs := ui.New(stdout), ui.New(stderr)
	usageError := func(format string, a ...any) int {
		errs.Error(fmt.Errorf(format, a...), "run `ovsq --help` for the commands and options")
		return 2
	}
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		out.Help(usageLine, intro, helpSections)
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	if args[0] == "version" || args[0] == "--version" {
		if len(args) > 1 {
			return usageError("ovsq %s takes no arguments", args[0])
		}
		fmt.Fprintln(stdout, "ovsq", version)
		return 0
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "init", "status", "diff", "run":
	case "update":
		return updateCmd(ctx, rest, out, errs, usageError)
	default:
		return usageError("unknown command %q: use init, status, diff, run, update or version", cmd)
	}
	fs := flag.NewFlagSet("ovsq "+cmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard) // errors are printed below, styled
	del := false
	path := ""
	fs.StringVar(&path, "p", "", "the folder; default: the current folder")
	fs.StringVar(&path, "path", "", "the folder; default: the current folder")
	if cmd == "run" {
		fs.BoolVar(&del, "delete", false, "also remove bucket keys whose file is gone from the folder")
	}
	// The flag package stops at the first argument that is not a flag, so
	// parse again after each one: `ovsq run -p DIR --delete` and
	// `ovsq run --delete -p DIR` both work.
	var positional []string
	for {
		if err := fs.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				out.Help(usageLine, intro, helpSections)
				return 0
			}
			return usageError("ovsq %s: %v", cmd, err)
		}
		if fs.NArg() == 0 {
			break
		}
		positional = append(positional, fs.Arg(0))
		rest = fs.Args()[1:]
	}
	pathSet := false
	fs.Visit(func(f *flag.Flag) { pathSet = pathSet || f.Name == "p" || f.Name == "path" })
	if pathSet && path == "" {
		return usageError("-p needs a folder")
	}
	// A bare FOLDER still works, as it did before -p.
	folder := "."
	switch {
	case len(positional) > 1 || (len(positional) == 1 && path != ""):
		return usageError("ovsq %s takes one folder, through -p", cmd)
	case path != "":
		folder = path
	case len(positional) == 1:
		folder = positional[0]
	}
	if st, err := os.Stat(folder); err != nil || !st.IsDir() {
		errs.Error(fmt.Errorf("%s is not a folder", folder), "pass an existing folder with -p, or leave -p out to use the current one")
		return 2
	}

	if cmd == "init" {
		return initCmd(folder, out, errs)
	}

	cfg, err := config.Load(folder, os.Environ())
	if err != nil {
		errs.Error(err, "")
		return 2
	}
	store, err := newStore(cfg)
	if err != nil {
		errs.Error(err, hint(err, cfg))
		return 2
	}
	abs, err := filepath.Abs(folder)
	if err != nil {
		abs = folder
	}
	t := cfg.Target
	dest := t.Bucket + "/" + t.Prefix + "/"
	if t.Subdir != "" {
		dest += t.Subdir + "/"
	}
	readOnly := cmd == "status" || cmd == "diff"
	title := "ovsq " + cmd
	if readOnly {
		title += " (dry run: writes nothing)"
	}
	out.Panel(title, [][2]string{
		{"Folder", abs},
		{"Syncs to", dest},
		{"Manifest", t.Bucket + "/" + cfg.ManifestKey()},
	})
	cache, err := state.Open(filepath.Join(folder, scan.CacheFile), readOnly)
	if err != nil {
		errs.Error(fmt.Errorf("opening the local cache: %w", err),
			"another ovsq run may hold it; wait for that one, or delete "+scan.CacheFile+" (it only saves re-hashing)")
		return 2
	}
	defer cache.Close()

	eng := &syncer.Engine{
		Root: folder, Cfg: cfg, Store: store, Cache: cache, Hash: state.SHA256File,
		Out: stdout, UI: out, BatchSize: 100, Workers: 8,
	}
	plan, err := eng.Prepare(ctx)
	if err != nil {
		errs.Error(err, hint(err, cfg))
		return 1
	}
	switch cmd {
	case "status":
		eng.Report(plan)
		return 0
	case "diff":
		eng.Diff(plan)
		return 0
	}
	if res := eng.Run(ctx, plan, del); res.Failed > 0 {
		if h := hint(res.LastErr, cfg); h != "" {
			out.Warn("%s", h)
		}
		return 1
	}
	return 0
}

// Swapped in tests.
var (
	newUpdater = update.GitHub
	executable = func() (string, error) {
		exe, err := os.Executable()
		if err != nil {
			return "", err
		}
		return filepath.EvalSymlinks(exe)
	}
)

func updateCmd(ctx context.Context, args []string, out, errs *ui.Printer, usageError func(string, ...any) int) int {
	fs := flag.NewFlagSet("ovsq update", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	check := fs.Bool("check", false, "only say whether a newer release exists")
	want := fs.String("version", "", "install this release instead of the newest")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			out.Help(usageLine, intro, helpSections)
			return 0
		}
		return usageError("ovsq update: %v", err)
	}
	if fs.NArg() > 0 {
		return usageError("ovsq update takes no folder")
	}
	target := strings.TrimPrefix(*want, "v")
	switch {
	case *want != "" && !update.Valid(target):
		return usageError("--version %q is not a release version like 0.3.0", *want)
	case *want != "" && *check:
		return usageError("--check looks for the newest release; leave out --version")
	case *want == "" && version == "dev":
		errs.Error(errors.New("this ovsq is a source build (version dev)"),
			"a release would replace your own build. To do that anyway, pass the\nrelease: ovsq update --version X.Y.Z")
		return 2
	}
	u := newUpdater()
	if target == "" {
		out.Step("Looking up the newest release...")
		latest, err := u.Latest(ctx)
		if err != nil {
			errs.Error(err, updateHint(err, ""))
			return 1
		}
		target = latest
		if !update.Newer(target, version) {
			out.Summary(fmt.Sprintf("ovsq %s is the newest release", version), false)
			return 0
		}
	}
	if *check {
		out.Summary(fmt.Sprintf("ovsq %s is out; you have %s. Run `ovsq update` to get it.", target, version), false)
		return 0
	}
	exe, err := executable()
	if err != nil {
		errs.Error(fmt.Errorf("finding this ovsq binary: %w", err), "")
		return 1
	}
	out.Step("Downloading ovsq %s for %s-%s...", target, runtime.GOOS, runtime.GOARCH)
	if err := u.Install(ctx, target, runtime.GOOS, runtime.GOARCH, exe); err != nil {
		errs.Error(err, updateHint(err, filepath.Dir(exe)))
		return 1
	}
	out.Summary(fmt.Sprintf("updated %s from %s to %s", exe, version, target), false)
	return 0
}

const installURL = "https://raw.githubusercontent.com/JasperHG90/openviking_extensions/main/packages/ov-sync-queue/install.sh"

// updateHint says what to do about a failed update, or "".
func updateHint(err error, dir string) string {
	var httpErr *update.HTTPError
	switch {
	case errors.As(err, &httpErr) && httpErr.RateLimited:
		return "GitHub allows 60 requests an hour without a token. Wait, or set\nGITHUB_TOKEN to any GitHub token and try again."
	case errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EROFS):
		return fmt.Sprintf("you may not write %s. Run it with sudo, or install to a folder\nof your own:\n  curl -fsSL %s | bash -s -- --to ~/.local/bin", dir, installURL)
	case isNetErr(err):
		return "cannot reach GitHub. Check your connection."
	}
	return ""
}

func initCmd(folder string, out, errs *ui.Printer) int {
	path := filepath.Join(folder, config.FileName)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, os.ErrExist) {
		errs.Error(fmt.Errorf("%s already exists", path), "edit it instead")
		return 2
	}
	if err != nil {
		errs.Error(err, "")
		return 2
	}
	defer f.Close()
	if _, err := f.WriteString(config.Starter); err != nil {
		errs.Error(err, "")
		return 2
	}
	next := "ovsq status"
	if folder != "." {
		next += " -p " + folder
	}
	out.Summary("wrote "+path, false)
	out.Step("Set prefix and subdir in it, then run `%s`", next)
	return 0
}
