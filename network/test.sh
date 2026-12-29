#!/usr/bin/env bash
# Shows in a throwaway cluster that a paid lane's agent reaches its model through the meter only,
# and that an agent that repeats merged changes can't look the answer up.
# Needs Docker, Go and KSail. It makes the cluster and deletes it again.
set -euo pipefail
cd "$(dirname "$0")"
kubeconfig="$PWD/cluster/kubeconfig"
out="$(mktemp -d)"
trap '(cd cluster && ksail cluster delete --force --kubeconfig "$kubeconfig") || true; rm -rf "$out"' EXIT

# With its own kubeconfig on every call, it can never touch another cluster.
k() { (cd cluster && ksail workload "$@" --kubeconfig "$kubeconfig" --context kind-kturbine-network); }

start() { # name, whose label it has, its port, and what it does
	sed -e "s/NAME/$1/" -e "s/role: engine/role: $2/" -e "s/NUMBER/$3/" -e "s/WHAT/$4/" pod.yaml >"$out/$1.yaml"
	k apply -f "$out/$1.yaml"
}

agent() { # name, whose label it has, and the ways out that have to work
	local name="$1" state=''
	start "$name" "$2" 8093 "agent, $3"
	for _ in $(seq 60); do
		state="$(k get pod "$name" -n kturbine-lanes -o 'jsonpath={.status.phase}')"
		case "$state" in Succeeded | Failed) break ;; esac
		sleep 2
	done
	echo "== $name ($state)"
	k logs "$name" -n kturbine-lanes | tail -n 6
	[ "$state" = Succeeded ]
}

lookups() { # name, how both lookups have to end, and what they have to say
	local name="$1" state='' said
	for _ in $(seq 90); do
		state="$(k get pod "$name" -n kturbine-lanes -o 'jsonpath={.status.phase}')"
		case "$state" in Succeeded | Failed) break ;; esac
		sleep 2
	done
	echo "== $name ($state)"
	for container in go system; do
		said="$(k logs "$name" -c "$container" -n kturbine-lanes)"
		echo "$container: $said"
		grep -q "$3" <<<"$said"
	done
	[ "$state" = "$2" ]
}

CGO_ENABLED=0 GOOS=linux go build -trimpath -o "$out/network" .
docker build -q -t kturbine-network:local -f Dockerfile "$out"
docker save -o "$out/image.tar" kturbine-network:local
(cd cluster && ksail cluster create --kubeconfig "$kubeconfig")
k import "$out/image.tar"
k apply -f "$PWD/services.yaml"
start model model 8092 model
start meter engine 8091 meter
start code code 8094 model # any server will do
k wait --for=condition=Ready pod/model pod/meter pod/code -n kturbine-lanes --timeout=120s

# First without the rules: if a way out does not work now, it proves nothing that it fails later.
agent open agent 'meter, model, code, internet, kubernetes, names, github, modules, web'
k apply -f "$PWD/rules.yaml"
agent ruled agent meter
agent closed closed 'model, code'
# A Pod that is not of a lane may go anywhere but to the meter, the model and the code.
agent stranger nobody 'internet, kubernetes, names, github, modules, web'

# A check may ask for no names either, but its questions have to fail at once. Without its own
# /etc/resolv.conf they wait, which shows that the rules drop them.
sed -e 's/NAME/slow/' -e '/# only in a check$/d' check.yaml >"$out/slow.yaml"
sed -e 's/NAME/check/' check.yaml >"$out/check.yaml"
k apply -f "$out/slow.yaml"
k apply -f "$out/check.yaml"
lookups slow Failed 'still waiting'
lookups check Succeeded 'failed at once'
