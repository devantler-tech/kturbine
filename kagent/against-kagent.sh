#!/usr/bin/env bash
# Runs the client against kagent's own endpoint and session service, without a
# cluster. Usage: against-kagent.sh <checkout of kagent at the version we run>
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
kagent="$(cd "$1" && pwd)"
work="$(mktemp -d)"
test_file="$kagent/go/core/internal/a2agateway/zz_engine_test.go"
trap 'rm -rf "$work" "$test_file"' EXIT
cp "$here/testdata/against_kagent.go.txt" "$test_file"
(cd "$work" && go work init "$kagent/go" "$here/..")
cd "$kagent/go"
GOWORK="$work/go.work" go test -race -count=1 ./core/internal/a2agateway -run TestEngineClientAgainstKagent
