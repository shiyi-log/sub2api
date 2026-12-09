#!/usr/bin/env bash
set -euo pipefail

if [[ -f sub2api/backend/cmd/server/VERSION && -f sub2api/.goreleaser.yaml ]]; then
  source_dir=sub2api
elif [[ -f backend/cmd/server/VERSION && -f .goreleaser.yaml ]]; then
  source_dir=.
else
  echo 'Sub2API source layout was not found at the selected ref.' >&2
  exit 1
fi
printf 'dir=%s\n' "$source_dir" >> "${GITHUB_OUTPUT:?}"
