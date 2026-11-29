#!/usr/bin/env bash
# tidy.sh
set -euo pipefail

docker run --rm \
  -v "$PWD/src:/src" \
  -w /src \
  golang:1.27.4-alpine \
  go mod tidy
