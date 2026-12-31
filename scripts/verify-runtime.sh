#!/usr/bin/env bash
# Drives a built acm the way a host agent does, and keeps the evidence.
#
# Usage: scripts/verify-runtime.sh
#   ACM_BIN=<path>       drive this binary instead of a fresh build, for example
#                        one from the base commit
#   EVIDENCE_DIR=<path>  keep the evidence here (default: a new temporary folder)
#
# It uses its own HOME and database. It never opens a real .acm/ directory.
# Exit 0: every check passed. Exit 1: a check failed. Exit 2: it could not run.
set -uo pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
evidence="${EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/acm-evidence.XXXXXX")}"
work="$(mktemp -d "${TMPDIR:-/tmp}/acm-verify.XXXXXX")"
# Without this check, an empty path would point below the root folder.
if [ -z "$evidence" ] || [ ! -d "$work" ]; then
  echo "verify-runtime: cannot create a temporary folder" >&2
  exit 2
fi
trap 'rm -rf -- "$work"' EXIT
failed=0

# Obviously fake, but shaped like a GitHub token so that redaction must act.
fake_secret="ghp_FAKE$(printf '0%.0s' {1..32})"

die() { echo "verify-runtime: $*" >&2; exit 2; }

record() {
  printf '%s\t%s\t%s\n' "$1" "$2" "$3" | tee -a "$evidence/results.tsv"
  if [ "$1" = FAIL ]; then failed=1; fi
}

# check <name> <evidence file> <command...>
check() {
  local name="$1" file="$2"
  shift 2
  if "$@"; then record PASS "$name" "$file"; else record FAIL "$name" "$file"; fi
}

acm() {
  env -i PATH="$PATH" HOME="$work/home" "$bin" --db "$work/acm.db" "$@"
}

# hook <event> <evidence name>: sends stdin as a Claude Code hook payload.
hook() {
  local status=0
  acm hook --agent claude-code --event "$1" >"$evidence/$2.out" 2>"$evidence/$2.err" || status=$?
  echo "$status" >"$evidence/$2.exit"
}

contains() { grep -qF -- "$2" "$evidence/$1"; }
lacks() { [ -s "$evidence/$1" ] && ! grep -qF -- "$2" "$evidence/$1"; }
exited_zero() { [ "$(cat "$evidence/$1.exit")" = 0 ]; }

build() {
  if [ -n "${ACM_BIN:-}" ]; then
    bin="$(realpath -- "$ACM_BIN")" || die "ACM_BIN does not exist"
  else
    bin="$work/acm"
    (cd "$repo" && CGO_ENABLED=0 GOWORK=off go build -o "$bin" ./cmd/acm) || die "the build failed"
  fi
  mkdir -p "$evidence" "$work/home" || die "cannot create the folders"
  : >"$evidence/results.tsv"
  acm version >"$evidence/version.txt" || die "the binary does not start"
}

# The prompt hook stores a statement, and a later session gets it back.
drive_recall() {
  echo '{"session_id":"s1","prompt_id":"p1","prompt":"Remember: the frobnicator uses port 4471 for the zebra listener"}' |
    hook UserPromptSubmit capture
  echo '{"session_id":"s2","prompt_id":"p2","prompt":"which port does the frobnicator zebra listener use?"}' |
    hook UserPromptSubmit recall
  check "recall: a new session gets the earlier statement" recall.out contains recall.out "port 4471"
}

# A secret is gone before it reaches the disk, in every file that acm writes.
drive_redaction() {
  echo "{\"session_id\":\"s3\",\"prompt_id\":\"p3\",\"prompt\":\"deploy with $fake_secret today\"}" |
    hook UserPromptSubmit secret
  acm grep deploy >"$evidence/redaction.txt"
  check "private: the stored prompt is redacted" redaction.txt contains redaction.txt "REDACTED"
  grep -rlF -- "$fake_secret" "$work" >"$evidence/secret-files.txt"
  check "private: no file holds the secret" secret-files.txt test ! -s "$evidence/secret-files.txt"
  stat -c '%a' "$work/acm.db" >"$evidence/mode.txt" 2>/dev/null || stat -f '%Lp' "$work/acm.db" >"$evidence/mode.txt"
  check "private: only the owner can read the database" mode.txt contains mode.txt 600
}

# turn <n>: the complete text of one long message.
turn() {
  printf 'turn %d ' "$1"
  printf 'lorem ipsum detail %.0s' {1..120}
  printf 'end-of-turn-%d.' "$1"
}

long_conversation() {
  local i role separator=""
  printf '{"agent":"claude-code","session_id":"s4","messages":['
  for i in {0..39}; do
    role=user
    if [ $((i % 2)) = 1 ]; then role=assistant; fi
    printf '%s{"role":"%s","external_id":"m%d","content":"%s"}' "$separator" "$role" "$i" "$(turn "$i")"
    separator=,
  done
  printf ']}'
}

# Compaction takes old text out of the window, and expand returns all of it.
# The text output of window and expand is shortened, so only --json is a proof.
drive_lossless() {
  local conversation summary old
  old="$(turn 1)"
  long_conversation >"$work/long.json"
  acm ingest --json <"$work/long.json" >"$evidence/ingest.json"
  conversation="$(grep -oE 'conv_[0-9a-f]+' "$evidence/ingest.json" | head -n 1)"
  acm window "$conversation" --json >"$evidence/window-before.json"
  acm compact "$conversation" --model-context-tokens 20000 >"$evidence/compact.txt"
  acm window "$conversation" --json >"$evidence/window-after.json"
  check "compact: the old text was in the window before" window-before.json contains window-before.json "$old"
  check "compact: the old text left the window" window-after.json lacks window-after.json "$old"
  summary="$(grep -oE 'sum_[0-9a-f]+' "$evidence/window-after.json" | head -n 1)"
  acm expand "$summary" --messages --json >"$evidence/expand.json"
  check "lossless: expand returns the complete old text" expand.json contains expand.json "$old"
}

# A broken payload never becomes a host error, and acm does not hide it.
drive_host_safety() {
  echo 'not json' | hook PostToolUse malformed
  check "host: a broken payload exits 0" malformed.exit exited_zero malformed
  check "host: a broken payload prints nothing to the host" malformed.out test ! -s "$evidence/malformed.out"
  acm doctor >"$evidence/doctor.txt" 2>&1
  check "host: doctor reports the failed hook" doctor.txt contains doctor.txt "hook(s) failed"
  check "host: the database is intact" doctor.txt contains doctor.txt "integrity:      ok"
}

build
drive_recall
drive_redaction
drive_lossless
drive_host_safety
echo "evidence: $evidence"
exit "$failed"
