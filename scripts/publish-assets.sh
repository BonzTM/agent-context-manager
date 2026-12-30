#!/usr/bin/env bash
# Uploads every file of the current directory to the GitHub release $TAG.
# A published asset never changes: an identical file is skipped, and a file with
# other bytes stops the script before it uploads anything. A rerun therefore
# completes a partly failed upload. Needs GH_TOKEN, GH_REPO and TAG.
set -euo pipefail

# An upload that broke leaves an asset with another state than "uploaded".
published="$(gh api "repos/$GH_REPO/releases/tags/$TAG" \
  --jq '.assets[] | select(.state == "uploaded") | .name')"

old="$(mktemp -d)"
missing=()
changed=0
for file in *; do
  if ! grep -Fxq -- "$file" <<<"$published"; then
    missing+=("$file")
    continue
  fi
  gh release download "$TAG" --pattern "$file" --dir "$old"
  if cmp -- "$file" "$old/$file"; then
    echo "$file is already published"
  else
    echo "::error::$file is published with other bytes; refusing to replace it"
    changed=1
  fi
done
if [ "$changed" -ne 0 ]; then exit 1; fi
if [ "${#missing[@]}" -eq 0 ]; then exit 0; fi

# --clobber can only replace an asset of a broken upload here.
gh release upload "$TAG" "${missing[@]}" --clobber
