---
description: "Sync a local folder into OpenViking through the ov-sync queue with ovsq and short-lived credentials from the lab, then check the whole pipeline on your laptop."
stale_after: 2027-02-27
sources:
  - resource: packages/ov-sync-queue/README.md
  - resource: packages/ov-sync-queue/e2e/pipeline.sh
  - resource: packages/ov-sync-queue/internal/s3store/s3store.go
  - resource: packages/ov-sync-queue/main.go
  - resource: .github/workflows/release.yaml
  - resource: packages/ov-sync-queue/install.sh
  - resource: packages/ov-sync-queue/internal/update/update.go
---

# Set up ovsq

This guide gets one local folder into OpenViking through the ov-sync queue.
`ovsq` puts the files in the `ov-sync` bucket, and the pipeline in
JasperHG90/localstack takes them from there.

`ovsq` runs on your laptop, never in CI. In CI, use the `openviking-sync`
action.

It needs no static key. `localstack token s3 local-ov-sync` turns your Vault
login into S3 credentials that last 15 minutes and may only touch
`ov-sync/JasperHG90/local/`. The consumer maps that prefix to
`viking://user/jasper/resources/local/`, and each folder you sync picks its
own place under it with `subdir`.

## Before you start

- The `localstack` CLI, logged in (`localstack login`), on the lab network.
- For the local check at the end: Docker, Go 1.26 or later, `jq` and
  `terraform` on PATH, and a localstack clone beside this repo (or
  `LOCALSTACK_DIR` pointing at it).

## Steps

### 1. Install ovsq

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
cd packages/ov-sync-queue
go build -o ~/.local/bin/ovsq .
```

### 2. Configure the folder

In the folder you want to sync:

```console
$ ovsq init
```

Then set two keys in the `ov-sync-queue.toml` it wrote:

```toml
[target]
prefix = "JasperHG90/local"     # the only prefix your credentials may write
subdir = "client_rituals"       # this folder's place under it
```

A file at `<folder>/docs/a.md` then lands at
`viking://user/jasper/resources/local/client_rituals/docs/a.md`.

What the three target keys do:

| Key | What it is | Set it to |
|---|---|---|
| `prefix` | The area of the bucket you write to, `<owner>/<name>`. The consumer maps each prefix to one OpenViking folder, and your credentials must allow it. | `JasperHG90/local` |
| `subdir` | This folder's place under the prefix, so several folders can share it. | A name per folder, e.g. `notes` or `client_rituals` |
| `source` | Names this folder's manifest, `<prefix>/_state/ovsq-<source>.json`: the record of what it uploaded. | Leave it empty. It defaults to the subdir with other characters made dashes (`client-rituals`). |

Give every folder a different `subdir`. Two folders with the same one
overwrite and delete each other's files. Never map the prefix to a folder that
holds other things, such as `resources/` itself: the consumer's catch-up
pass deletes every file under a mapped folder that has no bucket object. The `[sync]` filters choose which
files go; every key is in [the reference](../reference/ovsq-commands-and-config.md).

### 3. Get credentials

```bash
eval "$(localstack token s3 local-ov-sync)"
```

This sets `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` and
`AWS_SESSION_TOKEN` for 15 minutes. Run it again when they expire; `ovsq`
says when that happens. Outside the lab, any S3 key allowed to read, write
and delete under your prefix works the same way through those variables.

### 4. Sync

```console
$ ovsq status                    # count what would change; writes nothing
$ ovsq diff                      # list every file that differs from the bucket
$ ovsq run                       # upload new and changed files
$ ovsq run --delete              # also remove files you deleted locally
$ ovsq status -p ~/other/folder  # another folder than the current one
```

Each command first prints where the files go, then what it is doing:
scanning, reading the manifest, and a progress bar while it checks and
uploads files. The first run hashes every file, so a big folder takes a while;
later runs skip files whose size and modification time have not changed.

## Check it worked

- `ovsq status` after a run ends with `0 to upload, 0 to delete`.
- The files appear under
  `viking://user/jasper/resources/local/<subdir>/`. The consumer
  rate-limits its writes, so a large folder takes a while.

## When something goes wrong

`ovsq` prints the error and what to do about it. The common ones:

| Message | Cause and fix |
|---|---|
| `no S3 credentials found` | Nothing set the `AWS_*` variables in this shell. Run step 3. |
| `S3 refused the credentials: ExpiredToken` | The 15 minutes are up. Run step 3 again. |
| `S3 refused the credentials: AccessDenied` | `prefix` is not one the credentials may write. Use `JasperHG90/local` and pick your folder with `subdir`. |
| `cannot reach https://s3.lab.orangecluster.nl` | You are not on the lab network. |
| `no ov-sync-queue.toml in ...` | Run `ovsq init` in that folder, or pass the right one with `-p`. |
| `... lists ..., outside subdir ...; give this folder its own target.source` | Another folder writes the same manifest. Set `source` to a name of its own. |

## Upgrading from 0.1.0

0.2.0 defaults an empty `source` to the subdir. A config `ovsq init` wrote
in 0.1.0 says `source = "local"` and keeps its manifest. If you wrote
yours by hand, set a `subdir` and left `source` out, add
`source = "local"`: without it the next run starts a new manifest and
uploads every file again.

### Run the whole pipeline on your laptop

`e2e/pipeline.sh` runs `ovsq` through the whole pipeline in Docker. It is
local only and is not part of CI:

```console
$ cd packages/ov-sync-queue
$ ./e2e/pipeline.sh
```

It reads the set-up from your localstack clone:

- SeaweedFS's args, webhook config and IAM come from the jobspecs and
  Terraform.
- The receiver and the consumer run the `ov-sync-consumer` image that
  `services.tf` deploys.
- `ovsq` gets its credentials as `localstack token s3 local-ov-sync` does,
  from SeaweedFS's STS for the role `local-ov-sync`. The test checks they
  can write inside the prefix and are refused outside it.

The deployed image is built for linux/arm64. On an amd64 machine Docker
needs emulation (Docker Desktop has it), or set `OVSQ_E2E_CONSUMER=source`.

Only OpenViking and the Nomad and Vault token issuers are faked.

It ends with `PASS:` and the images it ran. Useful settings:

| Variable | Effect |
|---|---|
| `LOCALSTACK_DIR` | The localstack clone. Default: `../localstack` beside this repo. |
| `OVSQ_E2E_CONSUMER=source` | Build the receiver and consumer from the clone's `applications/ov-sync-consumer` instead of pulling the deployed image, to test a change before it is released. |
| `OVSQ_E2E_KEEP=1` | Leave the containers up after the run, to look around. |
| `OVSQ_E2E_S3_PORT`, `OVSQ_E2E_OV_PORT`, `OVSQ_E2E_NATS_MON_PORT` | Host ports, if the defaults (18335, 18080, 18222) are taken. |
