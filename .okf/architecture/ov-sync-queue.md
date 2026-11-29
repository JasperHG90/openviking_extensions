---
type: architecture
title: "ov-sync-queue: a local folder into the ov-sync bucket"
description: "How ovsq picks files, compares them with its manifest in the ov-sync bucket, and uploads and deletes, so ov-sync-consumer's queue carries them to OpenViking."
tags: [architecture, ov-sync-queue, go]
generated:
  by: claude-opus/5.5
  at: 2026-11-27
sources:
  - resource: "packages/ov-sync-queue/main.go"
  - resource: "packages/ov-sync-queue/internal/config/config.go"
  - resource: "packages/ov-sync-queue/internal/scan/scan.go"
  - resource: "packages/ov-sync-queue/internal/state/state.go"
  - resource: "packages/ov-sync-queue/internal/syncer/syncer.go"
  - resource: "packages/ov-sync-queue/internal/s3store/s3store.go"
  - resource: "packages/ov-sync-queue/internal/ui/ui.go"
  - resource: "packages/ov-sync-queue/internal/update/update.go"
---

# ov-sync-queue: a local folder into the ov-sync bucket

## The path a file takes

```mermaid
flowchart LR
  subgraph laptop["this repo: ovsq"]
    cfg["ov-sync-queue.toml"] --> scan["scan.Select"]
    scan --> cache[".ov-sync-queue.db<br/>size, mtime, sha256"]
    cache --> plan["syncer.Prepare<br/>compare with manifest"]
    plan --> run["syncer.Run<br/>PUT changed, DELETE gone"]
  end
  subgraph bucket["SeaweedFS bucket ov-sync"]
    obj["&lt;owner&gt;/&lt;name&gt;/[subdir/]path"]
    man["&lt;owner&gt;/&lt;name&gt;/_state/ovsq-&lt;source&gt;.json"]
  end
  run --> obj
  run --> man
  plan -. GET .-> man
  obj -- webhook --> q["JetStream OV_SYNC"]
  q --> consumer["ov-sync-consumer"]
  consumer --> ov["OpenViking<br/>viking:// folder from the prefix map"]
```

Everything right of the bucket lives in JasperHG90/localstack. ovsq's job ends
when the object and its manifest entry are in the bucket
([ADR 0002](../decisions/0002-ov-sync-queue-syncs-into-the-ov-sync-bucket-not-straight-to-the-queue.md)).

## One run

1. `config.Load` reads the TOML over defaults, applies `OVSQ_<SECTION>__<KEY>`
   overrides and refuses a prefix that is not `<owner>/<name>`. An empty
   `source` becomes the subdir with other characters made dashes, or
   `local`.
   `main` then checks the credential chain found a key (`s3store.CheckCredentials`)
   and prints a panel saying where the files go.
2. `scan.Select` walks the include folders (or `git ls-files` with
   `git_tracked_only`) and drops excluded folders, globs, wrong extensions,
   `_state/` and ovsq's own two files.
3. `syncer.Prepare` reads the manifest (missing means empty), hashes each file
   unless the cache's size and mtime match, and sorts files into upload,
   unchanged and skipped (over 16 MiB). Manifest entries with no selected file
   become deletes.
4. `syncer.Run` uploads in batches of 100, eight at a time, recording the hash
   of the bytes it actually sent, and writes the manifest after every full
   batch. With `--delete` it then removes gone keys. It writes the manifest
   once more if anything changed, then saves the cache. If the scan selected
   nothing while the manifest lists files, it refuses `--delete`. Manifest
   writes ignore Ctrl-C, so finished uploads stay recorded.
5. `ovsq status` and `ovsq diff` stop after step 3 and open the cache
   read-only, so they never write. `status` counts the plan; `diff` lists
   it, each upload marked new (not in the manifest) or changed.

Every line goes through `ui.Printer`: boxes, colour and a progress bar on a
terminal, plain lines with the same words anywhere else. `s3store` turns S3's
refusal codes into `ErrDenied` and an empty credential chain into `ErrNoCredentials`
(NoSuchKey becomes `syncer.ErrNotFound`), and
`main` prints each with what to do about it.

`ovsq update` (`internal/update`) finds the newest `ov-sync-queue-v*` release
through the GitHub API, downloads the archive for this OS and CPU, checks it
against the release's `SHA256SUMS`, and renames the new binary over the
running one. `install.sh` does the same from a shell, for a first install.

## Invariants

| Must stay true | Enforced by |
|---|---|
| The manifest only ever records what is in the bucket | `TestRunFailuresKeepManifestTrue` |
| Nothing is deleted without `--delete` | `TestRunDelete` |
| An empty scan (wrong or symlinked folder) never deletes the prefix | `TestDeleteSafety`, `TestSelection` |
| A cancelled run still records finished uploads | `TestManifestWriteSurvivesCancel` |
| `manifest.json`, the CI action's file, is never written | `TestRunUploadsAndWritesManifest` |
| A lost cache costs no upload | `TestRunUnchangedUploadsNothing` |
| `status` writes nothing | `TestStatusWritesNothing` |
| A folder with a subdir never runs on a manifest holding another folder's files | `TestSharedManifestIsRefused` |
| No multipart upload; files over 16 MiB are skipped | `TestRunSkipsLargeFiles`, `TestS3Store` |

`packages/ov-sync-queue/e2e/run.sh` runs the binary against a real SeaweedFS
with a no-list identity. It needs docker and is not a gate.

## Depicts

- Entry point: `packages/ov-sync-queue/main.go` (`ovsq init`, `status`, `diff`, `run`, `update`, `version`)
- Modules: `internal/config`, `internal/scan`, `internal/state`,
  `internal/syncer`, `internal/s3store`, `internal/ui`, `internal/update` under
  `packages/ov-sync-queue/`
- Invariants: the table above
