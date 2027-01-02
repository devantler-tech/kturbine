#!/usr/bin/env bash
# Builds the image and checks it without network, rights or a place to write.
# Usage: image/build.sh <image name and tag> [more options for docker build]
set -euo pipefail
cd "$(dirname "$0")/.."
image="$1"
shift
docker build --file image/Dockerfile --tag "$image" "$@" .

run_flags=(--rm --network none --read-only --cap-drop ALL --security-opt no-new-privileges)
run() {
	docker run "${run_flags[@]}" --entrypoint "$1" "$image" "${@:2}"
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

# Run the offline README example through the image's default entrypoint.
changes="$(docker run "${run_flags[@]}" "$image" market-changes \
	/usr/local/share/kturbine/examples/before.json \
	/usr/local/share/kturbine/examples/after.json)"
docker run "${run_flags[@]}" -i --entrypoint jq "$image" -es '
	length == 1 and (.[0] | length == 1) and
	(.[0][0] | .changes == ["toolCalling"] and .before.toolCalling == true and .after.toolCalling == false)
' <<<"$changes" >/dev/null || {
	printf 'unexpected market changes: %s\n' "$changes" >&2
	exit 1
}

# Beside Alpine's packages, the public image may hold these files only.
# shellcheck disable=SC2016 # the image's shell expands it
own="$(run sh -c 'find /usr/local /scripts /licenses /home /root /opt /srv /tmp /src -type f 2>/dev/null | sort | tr "\n" " "' || true)"
want='/licenses/go /licenses/kturbine /scripts/LICENSE.md /scripts/agent-claim.sh /scripts/markdown-structural-lines.awk /scripts/pr-body-contract.sh /scripts/pr-body-public-tlds.txt /scripts/scripts.sha256 /usr/local/bin/kturbine '
want+='/usr/local/share/kturbine/examples/after.json /usr/local/share/kturbine/examples/before.json '
[ "$own" = "$want" ] || {
	echo "the image holds other files: $own" >&2
	exit 1
}
echo "$image works"
