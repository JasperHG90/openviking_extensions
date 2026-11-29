---
type: decision
title: "ADR 0006: ovsq styles its output only on a terminal"
description: "ovsq draws boxes and colour with lipgloss when stdout is a terminal and prints plain lines otherwise, instead of moving to cobra and fang or styling always."
tags: [decision]
generated:
  by: claude-opus/5.5
  at: 2026-11-29T08:24:53Z
status: draft
sources:
  - resource: "packages/ov-sync-queue/internal/ui/ui.go"
  - resource: "packages/ov-sync-queue/main.go"
---

# ADR 0006: ovsq styles its output only on a terminal

## Context

`ovsq status` on a big folder printed nothing until it finished, and its
plain `error:` lines did not say what to do. The operator asked for output
like Typer's (the `localstack` CLI's): boxed help, coloured errors, and
feedback while it works. Scripts and the pipeline test also read the output,
so it has to stay parseable.

## Decision

`internal/ui` prints every line. When stdout or stderr is a terminal and
`NO_COLOR` is unset, it draws rounded boxes and colour with lipgloss and
rewrites a live count in place. Anywhere else it prints the same words as
plain lines. Errors carry a hint saying what to do.

Rejected:

- **cobra plus fang.** They give Typer-like help for free, but replace the
  flag parsing and every command's wiring for what is a handful of boxes.
- **Styling always.** Escape codes and box characters in a log or a pipe
  break the scripts that read the output.

The same request drew a progress bar in place of a line per file on a
terminal, and moved the file list out of `status` into its own command:
`status` counts what a run would do, `ovsq diff` lists every file that
differs (new, changed, gone). Rejected: keeping the list in `status`, which
buried the counts under thousands of lines on a big folder.

## Consequences

- One more dependency tree (lipgloss and its terminal helpers).
- Tests and scripts match the plain text, so a styled-only change cannot
  break them, and a wording change in plain text can.
