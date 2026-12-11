#!/usr/bin/env bash
# © 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
# SPDX-License-Identifier: MIT
#
# Licensed under the MIT License. See LICENSE in the repository root.
# https://ayode.institute

# Build and install Kudu. Run as your normal user; no elevated privileges are
# required. Kudu operates on a mounted Sassaby store, which this installer does
# not create or mount.
set -euo pipefail
project_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
bin_dir="${KUDU_BIN_DIR:-$HOME/.local/bin}"
share_dir="${KUDU_SHARE_DIR:-$HOME/.local/share/kudu/licenses}"
check_only=false
dry_run=false
for arg in "$@"; do
  case "$arg" in
    --check) check_only=true ;;
    --dry-run) dry_run=true ;;
    --help|-h) printf 'Usage: ./install.sh [--check | --dry-run]\nKUDU_BIN_DIR overrides ~/.local/bin. Requires Linux and Go >= 1.26.\n'; exit 0 ;;
    *) printf 'Unknown option: %s\n' "$arg" >&2; exit 2 ;;
  esac
done
[[ $(uname -s) == Linux ]] || { echo 'Kudu requires Linux.' >&2; exit 1; }
go_bin=$(command -v go || true)
go_ok() {
  [[ -n "$go_bin" ]] || return 1
  local version major minor
  version=$(GOTOOLCHAIN=local "$go_bin" version | awk '{print $3}')
  [[ $version =~ ^go([0-9]+)\.([0-9]+) ]] || return 1
  major=${BASH_REMATCH[1]}; minor=${BASH_REMATCH[2]}
  (( major > 1 || (major == 1 && minor >= 26) ))
}
if ! go_ok; then
  echo 'Go 1.26 or newer is required; install it and rerun.' >&2
  exit 1
fi
if $check_only; then
  echo 'Go 1.26 or newer is installed.'
  exit 0
fi
if $dry_run; then
  echo "Would test and build Kudu, then install $bin_dir/kudu."
  echo "Would install LICENSE and THIRD-PARTY-NOTICES.txt in $share_dir."
  exit 0
fi
cd -- "$project_dir"
GOTOOLCHAIN=local "$go_bin" test ./...
mkdir -p -- "$bin_dir" "$share_dir"
build_path=$(mktemp "$bin_dir/.kudu-build.XXXXXX")
trap 'rm -f -- "$build_path"' EXIT
CGO_ENABLED=0 GOTOOLCHAIN=local "$go_bin" build -trimpath -o "$build_path" ./cmd/kudu
chmod 0755 "$build_path"
mv -f -- "$build_path" "$bin_dir/kudu"
cp -- LICENSE THIRD-PARTY-NOTICES.txt "$share_dir/"
printf 'Installed %s/kudu\n' "$bin_dir"
case ":$PATH:" in *":$bin_dir:"*) ;; *) printf 'Add to your shell configuration: export PATH="%s:$PATH"\n' "$bin_dir" ;; esac
echo 'Kudu operates on a mounted Sassaby store; mount one before use.'
