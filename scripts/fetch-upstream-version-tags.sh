#!/usr/bin/env bash
# Add upstream's version tags to this clone for `git describe`.
#
# This fork publishes its own vX.Y.Z tags, so upstream can later release the
# same name for another commit. A tag that already exists here is never
# overwritten; upstream's namesake is only recorded under refs/upstream-tags.
set -euo pipefail

upstream=${1:-https://github.com/multica-ai/multica.git}
git fetch --no-tags --no-write-fetch-head "$upstream" '+refs/tags/v*:refs/upstream-tags/v*'
git for-each-ref --format='%(refname:lstrip=2) %(objectname)' refs/upstream-tags |
  while read -r tag object; do
    current=$(git rev-parse --quiet --verify "refs/tags/$tag" || true)
    if [ -z "$current" ]; then
      git update-ref "refs/tags/$tag" "$object" ''
    elif [ "$current" != "$object" ]; then
      echo "keeping this repository's $tag over upstream's"
    fi
  done
