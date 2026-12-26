#!/bin/sh
# Runs every test with the race detector and fails below the wanted coverage.
set -eu
cd "$(dirname "$0")"
minimum=90
profile=$(mktemp)
trap 'rm -f "$profile" "$profile.all" "$profile.func"' EXIT
go test -race -count=1 -coverprofile="$profile.all" -coverpkg=./internal/... ./...
grep -v /testkit/ "$profile.all" > "$profile"
go tool cover -func="$profile" > "$profile.func"
awk '$3 + 0 < 100' "$profile.func"
awk -v minimum="$minimum" '/^total:/ { found = 1; covered = $3 + 0 }
END { if (!found || covered < minimum) { print "Coverage is below " minimum "%"; exit 1 } }' "$profile.func"
