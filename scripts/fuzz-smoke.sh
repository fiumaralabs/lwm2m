#!/usr/bin/env bash
set -uo pipefail

cd "$(dirname "$0")/.." || exit 1

# Emit package and target separately: the same name can occur in many packages.
discover() {
  find . \( -type d \( -name .worktrees -o -name vendor -o -name .git \) -prune \) -o \
    \( -type f -name '*_test.go' -exec awk '
      /^func Fuzz[[:alnum:]_]+\(/ {
        name = $2
        sub(/\(.*/, "", name)
        path = FILENAME
        sub(/\/[^\/]+$/, "", path)
        print path, name
      }
    ' {} + \)
}

if [[ ${1:-} == --list && $# == 1 ]]; then
  discover
  exit $?
fi
if [[ $# != 0 ]]; then
  echo "usage: $0 [--list]" >&2
  exit 2
fi

targets=$(discover) || exit 1
if [[ -z $targets ]]; then
  echo "No fuzz targets found" >&2
  exit 1
fi
passed=0
failed=0
while read -r pkg target; do
  echo "Running $pkg $target"
  if go test "$pkg" -run '^$' -fuzz "^${target}$" -fuzztime "${FUZZTIME:-5s}"; then
    echo "PASS $pkg $target"
    ((passed+=1))
  else
    echo "FAIL $pkg $target"
    ((failed+=1))
  fi
done <<< "$targets"
echo "Fuzz targets: $((passed + failed)) total, $passed passed, $failed failed"
((failed == 0))
