#!/bin/sh
# Installs the latest Unyoke release on an Apple silicon Mac or an x86-64 Linux machine and
# starts its setup:
#   curl -fsSL https://raw.githubusercontent.com/vitalyiegorov/tart-runner-fleet/main/install.sh | sh
# It needs no root and writes only below the directory in ROOT. `fleet uninstall`
# removes that directory again (ADR 0110, ADR 0114).
set -eu
umask 077

fail() { printf '%s\n' "$*" >&2; exit 1; }

# sums checks the lines of a SHA256SUMS on standard input. shasum comes first, because the
# sha256sum of macOS accepts a list without a line.
sums() { if command -v shasum >/dev/null; then shasum -a 256 -c -; else sha256sum -c -; fi >/dev/null; }

# absolute prints the first path, or the second if the first is not absolute.
absolute() { case "$1" in /*) printf '%s' "$1" ;; *) printf '%s' "$2" ;; esac; }

# The whole script is one function, so a download cut short runs nothing.
main() {
  releases=https://github.com/vitalyiegorov/tart-runner-fleet/releases
  case "$(uname -s)/$(uname -m)" in
    Darwin/arm64)
      ROOT="$HOME/Library/Application Support/tart-runner-fleet"
      service="$HOME/Library/LaunchAgents/com.vitalyiegorov.tart-runner-fleet"
      services=.plist platform=darwin-arm64 controller=fleet ;;
    Linux/x86_64)
      ROOT="$(absolute "${XDG_DATA_HOME:-}" "$HOME/.local/share")/tart-runner-fleet"
      service="$(absolute "${XDG_CONFIG_HOME:-}" "$HOME/.config")/systemd/user/tart-runner-fleet"
      services='.service -authority.service -shadow.service -canary.service -updater.timer -updater.service'
      platform=linux-amd64 controller=fleet-linux-amd64 ;;
    *) fail 'An Apple silicon Mac or an x86-64 Linux machine is required.' ;;
  esac
  [ "$(id -u)" != 0 ] || fail 'Run this without sudo, as the user whose account will run the jobs.'
  installed=
  for end in $services; do [ ! -e "$service$end" ] || installed=yes; done
  if [ -e "$ROOT/state/installed-generation.json" ] ||
    { [ ! -e "$ROOT/state/setup.json" ] &&
      { [ -e "$ROOT/state/fleet.json" ] || [ -e "$ROOT/state/fleet.db" ] || [ "$installed" ]; }; }; then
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
    archive="tart-runner-fleet-$version-$platform.tar.gz"
    mkdir -p "$ROOT/releases"
    work=$(mktemp -d "$ROOT/releases/.generation-XXXXXX")
    trap 'rm -rf "$work"' EXIT
    trap 'exit 1' HUP INT TERM
    mkdir "$work/release"
    for asset in "$archive" SHA256SUMS; do
      curl -fsSL -o "$work/$asset" "$releases/download/$version/$asset"
    done
    line=$(grep "  $archive\$" "$work/SHA256SUMS") || fail 'The release does not list its own archive.'
    (cd "$work" && printf '%s\n' "$line" | sums) || fail 'The download does not match its checksum.'
    tar -xzf "$work/$archive" -C "$work/release"
    [ "$(cat "$work/release/RELEASE_VERSION")" = "$version" ] || fail 'The archive holds another release.'
    mv "$work/SHA256SUMS" "$work/release/SHA256SUMS"
    chmod 0700 "$work/release/fleet"
    mv "$work/release" "$release"
    rm -rf "$work"
    trap - EXIT HUP INT TERM
  fi
  # The directory may be older than this run, or half of a manual installation.
  (cd "$release" && sed -n "s/  $controller\$/  fleet/p" SHA256SUMS | sums) ||
    fail "$release is damaged. Delete it and run this again."
  # The first link, which uninstall needs. Updates move it.
  [ -e "$ROOT/current" ] || ln -sfn "$release" "$ROOT/current"
  # The script itself arrives on standard input, so the questions need the terminal.
  (: </dev/tty) 2>/dev/null || fail "Setup asks questions. Open a terminal and run: \"$release/fleet\" setup"
  exec "$release/fleet" setup </dev/tty
}

main
