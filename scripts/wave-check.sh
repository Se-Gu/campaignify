#!/usr/bin/env bash
# Usage: scripts/wave-check.sh <branch> <owned-pattern>...
#
# Lists the files <branch> changed relative to its merge base with main
# (git diff main...<branch>) that the agent did not own, and exits 1 if there
# are any. A file is owned when it matches at least one pattern and no
# exclusion. Patterns are shell globs in which `*` also matches `/`; a pattern
# starting with `!` excludes. Quote the patterns so the shell does not expand
# them. Example:
#   scripts/wave-check.sh w2-segment 'backend/internal/segment/*' '!backend/internal/segment/rule.go'
# Set WAVE_CHECK_BASE to compare against a branch other than main.
set -euo pipefail

if [[ $# -lt 2 ]]; then
  echo "usage: $0 <branch> <owned-pattern>..." >&2
  exit 2
fi

branch=$1
shift
base=${WAVE_CHECK_BASE:-main}

include=()
exclude=()
for p in "$@"; do
  if [[ $p == '!'* ]]; then exclude+=("${p:1}"); else include+=("$p"); fi
done
if [[ ${#include[@]} -eq 0 ]]; then
  echo "wave-check: at least one owned pattern (not starting with !) is required" >&2
  exit 2
fi

owned() {
  local f=$1 p
  for p in "${exclude[@]+"${exclude[@]}"}"; do
    # Unquoted right-hand side: glob match, where * also matches /.
    [[ $f == $p ]] && return 1
  done
  for p in "${include[@]}"; do
    [[ $f == $p ]] && return 0
  done
  return 1
}

# --no-renames lists a rename as delete + add, so moving a file out of an
# unowned path is reported too.
changed=$(git diff --name-only --no-renames "$base...$branch")

offending=()
while IFS= read -r f; do
  [[ -z $f ]] && continue
  owned "$f" || offending+=("$f")
done <<< "$changed"

if [[ ${#offending[@]} -gt 0 ]]; then
  echo "wave-check: $branch changed ${#offending[@]} file(s) outside its owned paths:"
  printf '  %s\n' "${offending[@]}"
  exit 1
fi
echo "wave-check: OK ($branch changed only owned paths)"
