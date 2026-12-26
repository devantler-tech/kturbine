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
for tool in git gh jq curl; do run "$tool" --version | sed -n 1p; done
run gawk 'BEGIN { print "gawk " PROCINFO["version"] }'
for script in agent-claim.sh pr-body-contract.sh; do run bash -n "/scripts/$script"; done
for terms in /licenses/kturbine /licenses/go /scripts/LICENSE.md; do run test -s "$terms"; done

# Beside Alpine's packages, the public image may hold these files only.
# shellcheck disable=SC2016 # the image's shell expands it
own="$(run sh -c 'find /usr/local /scripts /licenses /home /root /opt /srv /tmp /src -type f 2>/dev/null | sort | tr "\n" " "' || true)"
want='/licenses/go /licenses/kturbine /scripts/LICENSE.md /scripts/agent-claim.sh /scripts/markdown-structural-lines.awk /scripts/pr-body-contract.sh /scripts/pr-body-public-tlds.txt /scripts/scripts.sha256 /usr/local/bin/kturbine '
[ "$own" = "$want" ] || {
	echo "the image holds other files: $own" >&2
	exit 1
}
echo "$image works"
