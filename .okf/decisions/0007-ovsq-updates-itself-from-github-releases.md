---
type: decision
title: "ADR 0007: ovsq updates itself from GitHub releases"
description: "ovsq update and install.sh fetch the newest release archive, check it against SHA256SUMS and replace the binary, instead of a Homebrew tap or go install."
tags: [decision]
generated:
  by: claude-opus/5.5
  at: 2026-11-29T10:14:20Z
status: draft
sources:
  - resource: "packages/ov-sync-queue/internal/update/update.go"
  - resource: "packages/ov-sync-queue/install.sh"
---

# ADR 0007: ovsq updates itself from GitHub releases

## Context

Installing `ovsq` meant picking a platform and pasting a `curl | tar` line,
and updating meant doing it again by hand. The operator asked for an
installer and a self-update command. Releases already carry one archive per
platform and a `SHA256SUMS` ([ADR 0005](0005-ship-ovsq-as-stamped-static-binaries-from-the-release-workflow.md)).

## Decision

`install.sh` and `ovsq update` both read the GitHub releases, pick the
newest stable `ov-sync-queue-v*` tag by version, download the archive for
this OS and CPU, check it against `SHA256SUMS`, and rename the binary into
place. The release attaches `install.sh` pinned to its own version, as
ov-skills does.

Rejected:

- **A Homebrew tap.** A second repository to keep in step with every
  release, and most Linux hosts here have no brew.
- **`go install`.** Needs a Go toolchain, and the binary reports no version.

## Consequences

- Updates need GitHub reachable; the API's unauthenticated limit is 60
  requests an hour, plenty for a person.
- The checksum guards against a broken download, not a compromised
  release: both come from the same place.
- `ovsq update` cannot replace a binary in a folder the user may not
  write; it says so and points at `install.sh --to`.
