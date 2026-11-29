#!/usr/bin/env bash
# collect-licenses.sh
set -euo pipefail

if [[ "${1:-}" == --help || "${1:-}" == -h ]]; then
  cat -- "${BASH_SOURCE[0]}"
  exit
fi

tmp="$(mktemp)"
trap 'rm -f "$tmp"' EXIT

docker run --rm \
  -v "$PWD:/workspace:ro" \
  -w /workspace/src \
  golang:1.27.4-alpine \
  sh -euc '
    export CGO_ENABLED=0 GOOS=linux GOFLAGS=-mod=readonly

    go install github.com/google/go-licenses/v2@latest >&2
    go-licenses save . \
      --ignore="$(go list -m)" \
      --save_path=/tmp/licenses >&2

    mkdir -p /tmp/licenses/go
    cp "$(go env GOROOT)/LICENSE" /tmp/licenses/go/

    find /tmp/licenses -type f | sort | while IFS= read -r file; do
      printf "%s\n%s\n\n" \
        "================================================================================" \
        "${file#/tmp/licenses/}"
      cat "$file"
      printf "\n\n"
    done
  ' > "$tmp"

mv -- "$tmp" THIRD-PARTY-LICENSES
echo "Generated THIRD-PARTY-LICENSES"
