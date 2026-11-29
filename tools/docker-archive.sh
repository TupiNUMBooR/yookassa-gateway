#!/usr/bin/env bash
# docker-archive.sh
set -euo pipefail

if [[ "${1:-}" == --help || "${1:-}" == -h ]]; then
  cat -- "${BASH_SOURCE[0]}"
  exit
fi

description=$(git describe --tags --long --abbrev=8 --match '[0-9]*.[0-9]*.[0-9]*')
[[ "$description" =~ ^([0-9]+\.[0-9]+\.[0-9]+)-([0-9]+)-(g[0-9a-f]+)$ ]] \
  || { echo "Invalid release tag: $description" >&2; exit 78; }

version="${BASH_REMATCH[1]}"
commits="${BASH_REMATCH[2]}"
hash="${BASH_REMATCH[3]}"
dirty=$(git status --porcelain)

if [[ "$commits" != 0 || -n "$dirty" ]]; then
  version+="-$commits.$hash"
  [[ -z "$dirty" ]] || version+=.dirty
fi

export VERSION="$version"

name="$(basename "$(git remote get-url origin)" .git)"
archive="$name-$version.tar.gz"
tmp="$(mktemp)"
trap 'rm -f "$tmp"' EXIT

images=$(docker compose config --images | sort -u)
save_images=()

echo "Building $version"
docker compose build

while IFS= read -r image; do
  latest="${image%:*}:latest"
  docker image tag "$image" "$latest"
  save_images+=("$image" "$latest")
done <<< "$images"

echo "Exporting $archive"
docker image save "${save_images[@]}" | gzip > "$tmp"
mv -- "$tmp" "$archive"

echo "Archived to $archive ($(du -h "$archive" | cut -f1))"
