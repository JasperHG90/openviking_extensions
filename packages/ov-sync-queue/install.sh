#!/usr/bin/env bash
# install.sh: install ovsq, the ov-sync-queue CLI.
#
#   curl -fsSL https://raw.githubusercontent.com/JasperHG90/openviking_extensions/main/packages/ov-sync-queue/install.sh | bash
#
# Options (after the pipe, pass them with `bash -s -- ...`):
#   --version <v>   Install this release, e.g. 0.2.0. Default: the newest,
#                   or, in the copy attached to a release, that release.
#   --to <dir>      Install into this folder. Default: ~/.local/bin
#
# It downloads the archive for this machine from the GitHub release, checks
# it against the release's SHA256SUMS, and puts ovsq in the folder. Run it
# again, or `ovsq update`, to move to a newer release.
set -euo pipefail
# Everything runs from main, called on the last line, so a download cut off
# part way through runs nothing.

REPO="JasperHG90/openviking_extensions"
TAG_PREFIX="ov-sync-queue-v"
# A release stamps its own version here, so the installer attached to a
# release installs that release. Empty in the repository: the newest.
PINNED_VERSION=""

main() {
VERSION="$PINNED_VERSION"
DEST="$HOME/.local/bin"

say() { echo "ovsq install: $*"; }
die() { echo "ovsq install: $*" >&2; exit 1; }

usage() {
  cat <<EOF
Usage: install.sh [--version <v>] [--to <dir>]
  --version <v>   Install this release, e.g. 0.2.0. Default: the newest,
                  or, in the copy attached to a release, that release.
  --to <dir>      Install into this folder. Default: ~/.local/bin
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --version) [[ $# -ge 2 ]] || die "--version needs a value"; VERSION="${2#v}"; shift 2 ;;
    --to) [[ $# -ge 2 ]] || die "--to needs a folder"; DEST="$2"; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) usage >&2; die "unknown option: $1" ;;
  esac
done

if [[ -n "$VERSION" && ! "$VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  die "--version $VERSION is not a release version like 0.2.0"
fi

for tool in curl tar uname; do
  command -v "$tool" >/dev/null || die "needs $tool on PATH"
done
if command -v sha256sum >/dev/null; then
  sha256() { sha256sum "$1" | cut -d' ' -f1; }
elif command -v shasum >/dev/null; then
  sha256() { shasum -a 256 "$1" | cut -d' ' -f1; }
else
  die "needs sha256sum or shasum on PATH, to check the download"
fi

case "$(uname -s)" in
  Darwin) os=darwin ;;
  Linux) os=linux ;;
  *) die "no ovsq build for $(uname -s); build it from source with Go" ;;
esac
case "$(uname -m)" in
  arm64|aarch64) arch=arm64 ;;
  x86_64|amd64) arch=amd64 ;;
  *) die "no ovsq build for $(uname -m); build it from source with Go" ;;
esac

# The newest stable ovsq version. The repository releases several packages,
# so /releases/latest could name another one: filter the list by tag prefix
# and sort by version, since the API orders by creation date. No jq: this
# runs on whatever machine curls it.
latest_version() {
  curl -fsSL "https://api.github.com/repos/$REPO/releases?per_page=100" \
    | tr ',' '\n' \
    | awk -F'"' -v prefix="$TAG_PREFIX" '
        $2 == "tag_name"   { tag = $4; next }
        $2 == "prerelease" {
          if ($0 !~ /true/ && index(tag, prefix) == 1) print substr(tag, length(prefix) + 1)
        }' \
    | sort -V \
    | tail -n1
}

if [[ -z "$VERSION" ]]; then
  say "looking up the newest release..."
  VERSION="$(latest_version)" || true
  [[ -n "$VERSION" ]] || die "could not list the releases on GitHub (no connection, or its limit of 60 requests an hour without a token is used up); try again later, or pass --version"
fi

asset="ovsq-$VERSION-$os-$arch.tar.gz"
base="https://github.com/$REPO/releases/download/$TAG_PREFIX$VERSION"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

say "downloading ovsq $VERSION for $os-$arch..."
curl -fsSL -o "$tmp/$asset" "$base/$asset" || die "no $asset in release $TAG_PREFIX$VERSION"
curl -fsSL -o "$tmp/SHA256SUMS" "$base/SHA256SUMS" || die "release $TAG_PREFIX$VERSION has no SHA256SUMS"
want="$(awk -v f="$asset" '$2 == f || $2 == "./" f { print $1 }' "$tmp/SHA256SUMS")"
[[ -n "$want" ]] || die "SHA256SUMS lists no $asset"
got="$(sha256 "$tmp/$asset")"
[[ "$got" == "$want" ]] || die "checksum mismatch for $asset: got $got, want $want"

tar -xzf "$tmp/$asset" -C "$tmp" ovsq
mkdir -p "$DEST"
# Through a temp name and a rename, so a running ovsq is never half written.
cp "$tmp/ovsq" "$DEST/.ovsq.new"
chmod 755 "$DEST/.ovsq.new"
mv -f "$DEST/.ovsq.new" "$DEST/ovsq"

say "installed $("$DEST/ovsq" version) to $DEST/ovsq"
case ":$PATH:" in
  *":$DEST:"*) ;;
  *) say "$DEST is not on your PATH. Add this to your shell's rc file:"
     echo "  export PATH=\"$DEST:\$PATH\"" ;;
esac
}

main "$@"
