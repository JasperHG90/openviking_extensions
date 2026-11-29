# ov-sync-queue

Mirror a local folder into the `ov-sync` bucket, so OpenViking gets it through
the queue instead of straight from your laptop.

`ovsq` is the local cousin of the `openviking-sync` GitHub action in
JasperHG90/localstack. It uploads files to one prefix of the SeaweedFS bucket
`ov-sync`. Each upload fires the bucket's webhook, a receiver puts it on the
JetStream stream `OV_SYNC`, and `ov-sync-consumer` writes it to OpenViking
behind a worker pool, a rate limit, retries and a dead-letter subject.
`ov-sync` (the Python package next door) writes to OpenViking directly and
gets none of that.

```console
$ cd ~/notes
$ ovsq init                          # writes ov-sync-queue.toml; set prefix and subdir
$ eval "$(localstack token s3 local-ov-sync)"   # 15-minute S3 credentials
$ ovsq status                        # count what would change; writes nothing
$ ovsq diff                          # list every file that differs from the bucket
$ ovsq run                           # upload new and changed files
$ ovsq run --delete                  # also remove keys whose file is gone
$ ovsq status -p ~/other             # another folder than the current one
```

## Install

```bash
curl -fsSL https://raw.githubusercontent.com/JasperHG90/openviking_extensions/main/packages/ov-sync-queue/install.sh | bash
```

The installer finds the newest `ov-sync-queue-v*` release, picks the build
for your machine (macOS or Linux, Apple Silicon/ARM or Intel), checks it
against the release's `SHA256SUMS`, and puts `ovsq` in `~/.local/bin`. It
tells you if that folder is not on your PATH. Options go after
`bash -s --`: `--version 0.2.0` installs a given release, `--to DIR`
another folder.

Update later with:

```console
$ ovsq update            # replace this ovsq with the newest release
$ ovsq update --check    # only say whether there is one
```

Releases after 0.2.0 have `ovsq update`; from 0.2.0 or older, run the
installer again. A source build (`ovsq version` says `dev`) only updates
with `--version`, so a release never replaces your own build by surprise.
Set `GITHUB_TOKEN` if GitHub's limit of 60 requests an hour gets in the way.

Or build it from source with Go 1.26 or later:

```bash
git clone https://github.com/JasperHG90/openviking_extensions
cd openviking_extensions/packages/ov-sync-queue
go build -o ~/.local/bin/ovsq .
```

## Before files reach OpenViking

`ovsq` delivers files into the bucket. Localstack decides whether they go
further, in two places:

1. **The prefix map** (`deployments/applications/services.tf`) maps a
   prefix to a `viking://` folder. A prefix missing there reaches the bucket
   and goes no further. `JasperHG90/local/` maps to
   `viking://user/jasper/resources/local/`.
2. **The role `local-ov-sync`**, which `localstack token s3 local-ov-sync`
   assumes for you. Its credentials last 15 minutes and may get, put and
   delete only under `ov-sync/JasperHG90/local/`. `ovsq` never lists the
   bucket, so it needs no List.

So in the lab every folder uses the prefix `JasperHG90/local` and picks its
own place with `subdir`. [Set up ovsq](../../docs/how-to/set-up-ovsq.md)
walks through it.

## How it works

It uses the CI action's logic:

1. Pick the files the config selects.
2. Hash each one, skipping files whose size and mtime match the local cache
   (`.ov-sync-queue.db`).
3. Read this source's manifest, `<prefix>/_state/ovsq-<source>.json`, which
   maps each synced path to its sha256. A missing manifest is empty.
4. Upload files whose hash differs, in batches of 100, writing the manifest
   after each batch, so a run you stop keeps its progress.
5. With `--delete`, remove keys the manifest lists whose file is gone. If the
   scan selected no files at all, it removes nothing and exits 1: an empty
   scan is likelier a wrong folder than an emptied one.
6. Write the manifest as the bucket now stands. A failed upload keeps its old
   entry and a failed delete keeps its entry, so the next run retries exactly
   those, and the run exits 1.

The manifest in the bucket is the record of truth. Delete the local cache and
the next run re-hashes everything but uploads nothing that has not changed.

### Sharing a prefix

Each source owns its own manifest, so `ovsq` and the CI action (which owns
`_state/manifest.json`) never delete each other's files, and neither do two
folders with different `source` values. What they must not do is write the
same keys: give each source its own `subdir`, or sync different files.

### Limits

- Files over 16 MiB are skipped and reported, never uploaded: a larger file
  would go up as a multipart upload, which was never tested against
  SeaweedFS, and OpenViking refuses files over 8 MB anyway. A file that grows
  past the limit keeps its last copy in the bucket.
- The consumer decides what OpenViking does with a file: text is written as
  is, images get their own folder, other binaries are skipped.

## Config

`ov-sync-queue.toml` in the folder root, as `ovsq init` writes it:

```toml
[target]
bucket = "ov-sync"
endpoint = "https://s3.lab.orangecluster.nl"
region = "us-east-1"
prefix = "JasperHG90/local"   # <owner>/<name>, required: the area you may write
subdir = "notes"              # this folder's place under the prefix
source = ""                   # names the manifest; empty: from the subdir

[sync]
include_folders = []          # e.g. ["docs", ".okf"]; empty means everything
include_extensions = [".md", ".txt", ".csv", ".json", ".yaml", ".yml", ".toml", ".html", ".png", ".jpg", ".jpeg", ".gif", ".webp"]
exclude_folders = [".git", ".obsidian", ".trash", ".venv", "__pycache__", "node_modules"]
exclude = []                  # globs, e.g. "drafts/**", "*.tmp.md"
git_tracked_only = false      # true: only files git ls-files lists
```

Any key can be overridden with `OVSQ_<SECTION>__<KEY>`, for example
`OVSQ_TARGET__PREFIX=JasperHG90/notes` or
`OVSQ_SYNC__INCLUDE_FOLDERS='["docs"]'`. Every key, default and exit code is
in [the reference](../../docs/reference/ovsq-commands-and-config.md).

## Credentials

The standard chain, first match wins: `AWS_ACCESS_KEY_ID`,
`AWS_SECRET_ACCESS_KEY` and `AWS_SESSION_TOKEN`; then `MINIO_ROOT_USER` and
`MINIO_ROOT_PASSWORD`; then the AWS shared credentials file (`AWS_PROFILE`
picks the profile). In the lab, `eval "$(localstack token s3 local-ov-sync)"`
sets the first three for 15 minutes.

## Output

On a terminal `ovsq` draws boxes and colour, Typer style: a panel saying
where the files go, a line per step (scanning, reading the manifest), a
progress bar while it checks, uploads and deletes files, and a closing
summary. Piped, it prints a line per upload or delete, and a count at each
tenth while checking. Errors come in a red panel with what to do about them.
Piped or redirected, or with `NO_COLOR` set, it prints the same words as
plain lines.

## Development

Release it with the `release` workflow (package `ov-sync-queue`). It runs
`check.sh`, tags `ov-sync-queue-vX.Y.Z`, and attaches an archive per
platform holding the binary with the version stamped in, `SHA256SUMS`, and
`install.sh` pinned to that release.

```console
$ ./check.sh          # gofmt, go vet, go test: the same gate CI and the loop run
$ ./e2e/run.sh        # against a real SeaweedFS in docker; not a gate
$ ./e2e/pipeline.sh   # LOCAL ONLY: the whole pipeline, see below
```

`e2e/pipeline.sh` runs ovsq through the whole pipeline in docker, as close
to production as a laptop gets. It needs a clone of localstack
(`LOCALSTACK_DIR`, default `../localstack` beside this repo), so it is local
only: CI has no clone, and it is not a gate.

- SeaweedFS and NATS run the images localstack pins. SeaweedFS runs the
  jobspec's own args, webhook config and `master.toml`, read from
  `seaweedfs.hcl`, inside the receiver's network namespace, so its webhook
  reaches the receiver on 127.0.0.1 as in production.
- The receiver and the consumer run the `ov-sync-consumer` image
  `services.tf` deploys, at the tag it pins, with the jobspec's environment.
  That image is linux/arm64, so an amd64 host needs Docker's emulation.
  `OVSQ_E2E_CONSUMER=source` builds them from the clone instead, to test a
  change before it is released.
- ovsq gets its credentials as `localstack token s3 local-ov-sync` does:
  SeaweedFS's STS trades a Vault-style identity token for that role. It
  writes under `local_ov_sync_prefix`, into the folder the consumer's prefix
  map names, and the test checks the credentials are refused outside it.
- The consumer gets S3 credentials the production way: SeaweedFS's STS trades
  a Nomad-style workload token for the role `ov-sync-consumer.hcl` names,
  with `defaultEffect` Deny. SeaweedFS's `iam.json` is built as production
  builds it: `terraform console` evaluates `services.tf`'s own `iam_members`
  expression, and the result fills `seaweedfs.hcl`'s template. Only the
  two OIDC issuer URLs and the operator entity's id are swapped for fake
  ones. So the test needs terraform
  on PATH, and a change to the role, policy or trust in localstack shows up
  in the next run.
- Only OpenViking and the Nomad and Vault token issuers are faked
  (`e2e/pipeline/`).
  The catch-up pass is pushed out to 24h, so every change must arrive
  through an event.

It checks that text files and a PNG under a `subdir` reach OpenViking:
upload, edit, replace, and delete, with the image compared byte for byte.
It also checks that the consumer never touches ovsq's manifest, that
emptied folders are removed, and that no event fails or is dead-lettered.
The fake OpenViking keeps a deleted image's folder as an empty ghost, as
real OpenViking does, so the consumer's handling of that is tested too. `OVSQ_E2E_KEEP=1` leaves the containers up after a run.

The repo's `prek run --all-files` runs `check.sh` through the
`go-ov-sync-queue` hook, so the repo's gates now need Go on PATH.

Design notes: [architecture](../../.okf/architecture/ov-sync-queue.md) and
ADRs [0002](../../.okf/decisions/0002-ov-sync-queue-syncs-into-the-ov-sync-bucket-not-straight-to-the-queue.md),
[0003](../../.okf/decisions/0003-each-ovsq-source-owns-its-own-manifest-in-the-bucket.md)
and [0004](../../.okf/decisions/0004-ovsq-is-written-in-go.md).
