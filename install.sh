#!/bin/sh
# Installs the latest Unyoke release on an Apple silicon Mac and starts its setup:
#   curl -fsSL https://raw.githubusercontent.com/vitalyiegorov/tart-runner-fleet/main/install.sh | sh
# It needs no root and writes only below the directory in ROOT. `fleet uninstall`
# removes that directory again (ADR 0110).
set -eu
umask 077

fail() { printf '%s\n' "$*" >&2; exit 1; }

# The whole script is one function, so a download cut short runs nothing.
main() {
  releases=https://github.com/vitalyiegorov/tart-runner-fleet/releases
  ROOT="$HOME/Library/Application Support/tart-runner-fleet"
  plist="$HOME/Library/LaunchAgents/com.vitalyiegorov.tart-runner-fleet.plist"

  [ "$(uname -s)/$(uname -m)" = Darwin/arm64 ] || fail 'An Apple silicon Mac is required.'
  [ "$(id -u)" != 0 ] || fail 'Run this without sudo, as the user who will stay logged in.'
  if [ -e "$ROOT/state/installed-generation.json" ] ||
    { [ ! -e "$ROOT/state/setup.json" ] &&
      { [ -e "$ROOT/state/fleet.json" ] || [ -e "$ROOT/state/fleet.db" ] || [ -e "$plist" ]; }; }; then
    printf 'Unyoke is already installed on this account. Nothing was changed.\n'
    return 0
  fi

  version=$(curl -fsSL "$releases/latest/download/RELEASE_VERSION")
  case "$version" in
    v*[!0-9A-Za-z.+-]* | [!v]* | '') fail 'The latest release has no usable version.' ;;
  esac
  release="$ROOT/releases/$version"
  if [ ! -e "$release" ]; then
    printf 'Downloading %s\n' "$version"
    archive="tart-runner-fleet-$version-darwin-arm64.tar.gz"
    mkdir -p "$ROOT/releases"
    work=$(mktemp -d "$ROOT/releases/.generation-XXXXXX")
    trap 'rm -rf "$work"' EXIT
    trap 'exit 1' HUP INT TERM
    mkdir "$work/release"
    for asset in "$archive" SHA256SUMS; do
      curl -fsSL -o "$work/$asset" "$releases/download/$version/$asset"
    done
    line=$(grep -F "  $archive" "$work/SHA256SUMS") || fail 'The release does not list its own archive.'
    (cd "$work" && printf '%s\n' "$line" | shasum -a 256 -c - >/dev/null) || fail 'The download does not match its checksum.'
    tar -xzf "$work/$archive" -C "$work/release"
    [ "$(cat "$work/release/RELEASE_VERSION")" = "$version" ] || fail 'The archive holds another release.'
    mv "$work/SHA256SUMS" "$work/release/SHA256SUMS"
    chmod 0700 "$work/release/fleet"
    mv "$work/release" "$release"
    rm -rf "$work"
    trap - EXIT HUP INT TERM
  fi
  # The directory may be older than this run, or half of a manual installation.
  (cd "$release" && grep '  fleet$' SHA256SUMS | shasum -a 256 -c - >/dev/null) ||
    fail "$release is damaged. Delete it and run this again."
  # The first link, which uninstall needs. Updates move it.
  [ -e "$ROOT/current" ] || ln -sfn "$release" "$ROOT/current"
  # The script itself arrives on standard input, so the questions need the terminal.
  (: </dev/tty) 2>/dev/null || fail "Setup asks questions. Open Terminal and run: \"$release/fleet\" setup"
  exec "$release/fleet" setup </dev/tty
}

main
