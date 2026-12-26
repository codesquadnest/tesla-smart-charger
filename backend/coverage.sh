#!/bin/sh
# Runs every test with the race detector and fails below the wanted coverage.
set -eu
cd "$(dirname "$0")"
minimum=90
profile=$(mktemp)
trap 'rm -f "$profile" "$profile.all"' EXIT
go test -race -count=1 -coverprofile="$profile.all" -coverpkg=./internal/... ./...
grep -v /testkit/ "$profile.all" > "$profile"
go tool cover -func="$profile" | awk '$3 + 0 < 100'
go tool cover -func="$profile" | awk -v minimum="$minimum" '/^total:/ {
	if ($3 + 0 < minimum) { print "Coverage is below " minimum "%"; exit 1 }
}'
