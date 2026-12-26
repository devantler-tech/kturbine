#!/usr/bin/env bash
# Builds the image and starts it once without network, rights or a place to write.
# Usage: image/build.sh <image name and tag> [more options for docker build]
set -euo pipefail
cd "$(dirname "$0")/.."
image="$1"
shift
docker build --file image/Dockerfile --tag "$image" "$@" .

run() {
	docker run --rm --network none --read-only --cap-drop ALL --security-opt no-new-privileges --entrypoint "$1" "$image" "${@:2}"
}

# Without settings the engine has to say so, and nothing else.
if said="$(run kturbine -config /none 2>&1)"; then
	echo "the engine started without settings" >&2
	exit 1
fi
[[ "$said" == *"settings: open /none"* ]] || {
	echo "the engine said: $said" >&2
	exit 1
}
[ "$(run id -u)" = 65532 ]
for tool in git gh jq curl; do run "$tool" --version | head -n 1; done
run gawk 'BEGIN { print "gawk " PROCINFO["version"] }'
for script in agent-claim.sh pr-body-contract.sh; do run bash -n "/scripts/$script"; done
echo "$image works"
