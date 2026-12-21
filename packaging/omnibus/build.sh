#!/usr/bin/env bash
set -euo pipefail
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
export FOREMAN_BINARY="$(realpath "${1:-$root/bin/foreman-linux-amd64}")"
export FOREMAN_LICENSE_BUNDLE="$(realpath "${2:-$root/bin/license-bundle}")"
export FOREMAN_PACKAGE_ITERATION="${3:-1}"
[[ -x "$FOREMAN_BINARY" && -d "$FOREMAN_LICENSE_BUNDLE" ]]
[[ "$FOREMAN_PACKAGE_ITERATION" =~ ^[0-9]+$ ]]
cd "$root/packaging/omnibus"
bundle install
bundle exec omnibus build foreman
if compgen -G "pkg/foreman-*.rpm" >/dev/null; then
  mkdir -p "$root/bin/rpm"
  cp pkg/foreman-*.rpm "$root/bin/rpm/"
elif compgen -G "pkg/foreman_*.deb" >/dev/null; then
  mkdir -p "$root/bin/deb"
  cp pkg/foreman_*.deb "$root/bin/deb/"
else
  echo "Foreman package was not produced" >&2
  exit 1
fi
