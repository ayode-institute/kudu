#!/usr/bin/env bash
# © 2024–2026 ĀYŌDÈ: Organization for the Advancement of Youth through Opportunities in Digital Education.
# SPDX-License-Identifier: MIT
#
# Licensed under the MIT License. See LICENSE in the repository root.
# https://ayode.institute

set -euo pipefail
project_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
KUDU_BIN_DIR="$tmp/bin" KUDU_SHARE_DIR="$tmp/share" "$project_dir/install.sh" --dry-run >/dev/null
[[ ! -e "$tmp/bin/kudu" ]] || { echo 'dry run created a binary' >&2; exit 1; }
[[ ! -e "$tmp/share" ]] || { echo 'dry run created a share directory' >&2; exit 1; }
KUDU_BIN_DIR="$tmp/bin" KUDU_SHARE_DIR="$tmp/share" "$project_dir/install.sh" --check >/dev/null
echo 'PASS: install dry-run and check'
