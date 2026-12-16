#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
workflow=.github/workflows/go-tests.yml
lock=.github/workflows/actions.lock
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# Execute the actual fingerprint run block with GitHub's bash options, without a YAML dependency.
awk '
  /^        id: fingerprint$/ { step = 1 }
  step && /^        run: \|$/ { script = 1; next }
  script && /^          / { print substr($0, 11); next }
  script { exit }
' "$root/$workflow" > "$tmp/fingerprint"
test -s "$tmp/fingerprint"

cd "$tmp"
git init -q repo
cd repo
git config user.name Fixture
git config user.email fixture@example.com
git config core.fileMode true
mkdir -p .github/workflows docs
cp "$root/$workflow" "$workflow"
cp "$root/$lock" "$lock"

commit() {
  git add -A
  git commit -qm fixture
  git rev-parse HEAD
}

key() {
  : > "$tmp/output"
  BASE=$1 HEAD=$2 PR=42 WORKFLOW_SHA=$base GITHUB_OUTPUT=$tmp/output \
    bash --noprofile --norc -eo pipefail "$tmp/fingerprint" >"$tmp/log" 2>&1 || {
      cat "$tmp/log" >&2
      return 1
    }
  awk -F= '/^key=/ { print $2 }' "$tmp/output"
}

present_key() {
  local result
  result=$(key "$@") || return
  [[ $result == passed-go-tests-* ]] || fail 'missing fingerprint'
  printf '%s\n' "$result"
}

fail() { printf '%s\n' "$*" >&2; exit 1; }

write_functions() {
  printf '%s\n' 'package fixture' '' > code.go
  printf 'func %s() int {\n\t// line 1\n\t// line 2\n\t// line 3\n\treturn %s\n\t// line 5\n\t// line 6\n\t// line 7\n}\n\n' \
    first "$1" second "$2" >> code.go
}

write_functions 0 0
printf '\0before\n' > 00.bin
printf '#!/bin/sh\n' > a.sh
cp a.sh b.sh
printf 'shared journal\n' > docs/decisions.md
base=$(commit)

write_functions 1 0
first=$(commit)
first_key=$(present_key "$base" "$first")
git switch -q --detach "$base"
write_functions 0 1
second=$(commit)
second_key=$(present_key "$base" "$second")
[[ $first_key != "$second_key" ]] || fail 'same hunk in different functions reused a key'

git switch -q --detach "$base"
printf '\0after\n' > 00.bin
chmod +x a.sh
mode_a=$(commit)
mode_a_key=$(present_key "$base" "$mode_a")
chmod -x a.sh
chmod +x b.sh
mode_b=$(commit)
mode_b_key=$(present_key "$base" "$mode_b")
[[ $mode_a_key != "$mode_b_key" ]] || fail 'binary change followed by a mode change on different paths reused a key'

git switch -q --detach "$base"
printf 'new master input\n' > elsewhere
printf 'master decision\n' >> docs/decisions.md
advanced=$(commit)
write_functions 1 0
printf 'PR decision\n' >> docs/decisions.md
rebased=$(commit)
rebased_key=$(present_key "$advanced" "$rebased")
[[ $rebased_key == "$first_key" ]] || fail 'rebase outside touched paths changed the key'

git switch -q --detach "$advanced"
printf '// base edits a touched file outside the hunk\n' >> code.go
touched_base=$(commit)
write_functions 1 0
printf '// base edits a touched file outside the hunk\n' >> code.go
rebased=$(commit)
rebased_key=$(present_key "$touched_base" "$rebased")
[[ $rebased_key != "$first_key" ]] || fail 'changed base blob on a touched path reused a key'

missing_key=$(key ffffffffffffffffffffffffffffffffffffffff "$first")
[[ -z $missing_key ]] || fail 'unknown base produced a key'
empty_key=$(key "$base" "$base")
[[ -z $empty_key ]] || fail 'empty patch produced a key'
printf 'Go tests cache key regression passed\n'
