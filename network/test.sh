#!/usr/bin/env bash
# Shows in a throwaway cluster that a paid lane's agent reaches its model through the meter only.
# Needs Docker, Go and KSail. It makes the cluster and deletes it again.
set -euo pipefail
cd "$(dirname "$0")"
kubeconfig="$PWD/cluster/kubeconfig"
out="$(mktemp -d)"
trap '(cd cluster && ksail cluster delete --force --kubeconfig "$kubeconfig") || true; rm -rf "$out"' EXIT

# With its own kubeconfig on every call, it can never touch another cluster.
k() { (cd cluster && ksail workload "$@" --kubeconfig "$kubeconfig" --context kind-kturbine-network); }

server() { # name, whose label it has, and its port
  sed -e "s/NAME/$1/" -e "s/paid: engine/paid: $2/" -e "s/NUMBER/$3/" server.yaml >"$out/$1.yaml"
  k apply -f "$out/$1.yaml"
}

agent() { # name, whose label it has, and the ways out that have to work
  local name="$1" who="$2" state=''
  sed -e "s/NAME/$name/" -e "s/paid: agent/paid: $who/" -e "s/WANTED/$3/" agent.yaml >"$out/$name.yaml"
  k apply -f "$out/$name.yaml"
  for _ in $(seq 100); do
    state="$(k get job "$name" -n paid-lane -o 'jsonpath={.status.succeeded}/{.status.failed}')"
    [ "$state" = / ] || break
    sleep 2
  done
  echo "== $name ($state)"
  k logs "job/$name" -n paid-lane | tail -n 6
  [ "$state" = 1/ ]
}

CGO_ENABLED=0 GOOS=linux go build -trimpath -o "$out/network" .
docker build -q -t kturbine-network:local -f Dockerfile "$out"
docker save -o "$out/image.tar" kturbine-network:local
(cd cluster && ksail cluster create --kubeconfig "$kubeconfig")
k import "$out/image.tar"
k apply -f "$PWD/services.yaml"
server model model 8092
server meter engine 8091
k wait --for=condition=Ready pod/model pod/meter -n paid-lane --timeout=120s

# First without the rules: if a way out does not work now, it proves nothing that it fails later.
agent open agent 'meter, model, internet, kubernetes, names'
k apply -f "$PWD/rules.yaml"
agent ruled agent meter
# A Pod that is not of the lane may go anywhere but to the meter and the model.
agent stranger nobody 'internet, kubernetes, names'
