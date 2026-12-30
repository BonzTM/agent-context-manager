#!/usr/bin/env bash
# Fails unless each package has a row in the package map of AGENTS.md, and its
# boundaryprobe/probe.go plants every import that the map forbids.
# `make boundary-check` runs this, and then proves that the linter rejects each
# planted import. A missing rule, row or planted import therefore fails the gate.
set -euo pipefail

module="$(go list -m)"
packages="$(go list ./... | sed "s#^$module/##")"

# rows prints "<package>|<allowed cell>" for each package of the map.
rows() {
  awk -F'|' '
    /^## / { inside = ($0 == "## Package Map") }
    inside && $2 ~ /`/ {
      n = split($2, names, ",")
      for (i = 1; i <= n; i++) { gsub(/[` ]/, "", names[i]); print names[i] "|" $4 }
    }' AGENTS.md
}

# forbidden prints the imports that the map forbids for one package.
forbidden() {
  local package="$1" allowed="$2" other named
  printf '%s\n' net net/http net/rpc net/smtp
  if [ "$package" != internal/store ]; then
    printf '%s\n' database/sql database/sql/driver github.com/pressly/goose/v3 modernc.org/sqlite
  fi
  for other in $packages; do
    case "$other" in "$package" | cmd/*) continue ;; esac
    named=no
    if [[ "$allowed" == *"\`${other#internal/}\`"* ]]; then named=yes; fi
    # "everything except" turns the named packages into the forbidden ones.
    if [[ "$allowed" == *"everything except"* ]]; then
      if [ "$named" = yes ]; then echo "$module/$other"; fi
    elif [ "$named" = no ]; then
      echo "$module/$other"
    fi
  done
}

map="$(rows)"
failed=0
for package in $packages; do
  probe="$package/boundaryprobe/probe.go"
  if ! row="$(grep "^$package|" <<<"$map")"; then
    echo "$package has no row in the package map of AGENTS.md"
    failed=1
    continue
  fi
  if [ ! -f "$probe" ]; then
    echo "$probe is missing"
    failed=1
    continue
  fi
  expected="$(forbidden "$package" "${row#*|}" | LC_ALL=C sort)"
  planted="$(sed -nE 's/^[[:space:]]+_ "([^"]+)".*/\1/p' "$probe" | LC_ALL=C sort)"
  if ! diff <(echo "$expected") <(echo "$planted"); then
    echo "$probe: < forbidden by the map but not planted; > planted but allowed"
    failed=1
  fi
done
exit "$failed"
