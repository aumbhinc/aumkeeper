#!/usr/bin/env bash
# Runs one shard of the cmd/myapp tests with the race detector (#1628).
#
#   scripts/test-app-shard.sh <shard> <shards>     e.g. 1 3, 2 3, then 3 3
#
# Go stops a package's tests after 10 minutes, and this package grew past
# that. The tests are dealt out in turn from go's own list, so a new test
# lands in a shard without anyone editing this file, and every test runs in
# exactly one shard.
#
# Match the local race suite deadline so a slow shard has room to finish.
# PKG and TEST_TIMEOUT can be set to try the script on another package.
set -euo pipefail

shard=${1:?shard number, from 1}
shards=${2:?number of shards}
pkg=${PKG:-./cmd/myapp}

if ! [[ $shard =~ ^[1-9][0-9]*$ && $shards =~ ^[1-9][0-9]*$ ]] || (( shard > shards )); then
  echo "shard must be between 1 and the number of shards" >&2
  exit 2
fi

# The assignment keeps go's exit status: a package that doesn't compile fails
# here instead of looking like a short list.
listed=$(go test -race -list '.*' "$pkg")
mapfile -t tests < <(grep -E '^(Test|Example|Fuzz)' <<<"$listed")

mine=()
for i in "${!tests[@]}"; do
  if (( i % shards == shard - 1 )); then mine+=("${tests[i]}"); fi
done
if (( ${#mine[@]} == 0 )); then
  echo "no tests in shard $shard of $shards (${#tests[@]} listed): refusing to pass" >&2
  exit 1
fi
echo "Shard $shard of $shards: ${#mine[@]} of ${#tests[@]} tests"

pattern=$(IFS='|'; echo "^(${mine[*]})\$")
exec go test -p 1 -race -count=1 -timeout "${TEST_TIMEOUT:-20m}" -run "$pattern" "$pkg"
