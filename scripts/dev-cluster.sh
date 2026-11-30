#!/usr/bin/env bash
# Manages the local kind cluster's static infrastructure, backing the kind cluster dependency in dev.yaml: the cluster
# itself, a local image registry, cert-manager, and hack/cluster/infra (the namespace, the throwaway PKI, a Temporal
# dev server, the control plane's Postgres, and the platform connector's client secret). Our own
# services (both API planes, the dev OIDC issuers, and the operator) are deployed and kept up to date by Tilt instead
# (see the Tiltfile and `dev tilt`).
#
#   scripts/dev-cluster.sh met    exit 0 when everything below is in place (always, in CI, which never needs a cluster)
#   scripts/dev-cluster.sh up     create the cluster if needed and apply the infrastructure; idempotent
#   scripts/dev-cluster.sh down   delete the cluster, the registry, and the exported certs
#
# `up` finishes by exporting the root CA and the dev-client cert into $CLUSTER_CERTS_DIR (default hack/cluster/.certs)
# for the `dev curl` helpers.
#
# Every kubectl and helm call is pinned to the kind context, so this never touches whatever cluster is current.
# Never use any of this outside local dev.
set -euo pipefail

cluster="tmprl-connector"
context="kind-$cluster"
ns="tmprl-system"
cert_manager_version="v1.21.3"
certs_dir="${CLUSTER_CERTS_DIR:-hack/cluster/.certs}"

# The local registry Tilt pushes images to, instead of loading every image into the node (kind load). It follows
# https://kind.sigs.k8s.io/docs/user/local-registry/: port 5001 because macOS's AirPlay receiver takes 5000. kind's
# node images (v0.27+) run containerd 2, which reads registry hosts from /etc/containerd/certs.d by default, so no
# containerd patch (or cluster recreation) is needed, even though `containerd config dump` shows config_path = ''.
reg_name="kind-registry"
reg_port="5001"
reg_hosts_dir="/etc/containerd/certs.d/localhost:$reg_port"

kc() { kubectl --context "$context" "$@"; }

# ensure_signing_key creates the devoidc signing key Secret once. cert-manager can't make a bare key, and regenerating
# it would invalidate every token minted so far.
ensure_signing_key() {
  kc -n "$ns" get secret devoidc-signing-key >/dev/null 2>&1 && return

  local tmp
  tmp="$(mktemp -d)"
  openssl ecparam -name prime256v1 -genkey -noout -out "$tmp/oidc-key.pem"
  kc -n "$ns" create secret generic devoidc-signing-key --from-file=oidc-key.pem="$tmp/oidc-key.pem"
  rm -rf "$tmp"
}

# ensure_registry starts the registry, aliases localhost:$reg_port on every node to it (localhost inside a node isn't
# the host's), puts it on the cluster's network, and advertises it with the standard local-registry-hosting ConfigMap,
# which is how Tilt finds it. Every step is idempotent, so it also wires a registry into an existing cluster.
ensure_registry() {
  if [[ "$(docker inspect -f '{{.State.Running}}' "$reg_name" 2>/dev/null || true)" != true ]]; then
    docker rm -f "$reg_name" >/dev/null 2>&1 || true
    docker run -d --restart=always -p "127.0.0.1:$reg_port:5000" --network bridge --name "$reg_name" registry:3
  fi

  local node
  for node in $(kind get nodes --name "$cluster"); do
    docker exec "$node" mkdir -p "$reg_hosts_dir"
    printf '[host."http://%s:5000"]\n' "$reg_name" | docker exec -i "$node" cp /dev/stdin "$reg_hosts_dir/hosts.toml"
  done

  if [[ "$(docker inspect -f '{{json .NetworkSettings.Networks.kind}}' "$reg_name")" == null ]]; then
    docker network connect kind "$reg_name"
  fi

  kc apply -f - <<EOF
apiVersion: v1
kind: ConfigMap
metadata:
  name: local-registry-hosting
  namespace: kube-public
data:
  localRegistryHosting.v1: |
    host: "localhost:$reg_port"
    help: "https://kind.sigs.k8s.io/docs/user/local-registry/"
EOF
}

# export_secret SECRET KEY FILE MODE writes one Secret key to FILE, only when FILE is missing or differs.
export_secret() {
  local secret=$1 key=$2 file=$3 mode=$4 data
  data="$(kc -n "$ns" get secret "$secret" -o jsonpath="{.data.${key//./\\.}}" | base64 -d)"
  if [[ -z $data ]]; then
    echo "error: secret $ns/$secret has no $key" >&2
    exit 1
  fi
  if [[ -f $file ]] && [[ "$(cat "$file")" == "$data" ]]; then
    return
  fi
  printf '%s\n' "$data" >"$file"
  chmod "$mode" "$file"
  echo "wrote $file"
}

# met reports whether the infrastructure is up: the cluster (with the data plane's port mapping), the registry,
# cert-manager, the PKI, the signing key, Temporal, Postgres (with Dex's database Secret), the platform client Secret,
# and the exported certs.
# `certificate --all` can't tell that a newly added Certificate was never applied, so new exported certs and Secrets
# must be checked here too, or an existing cluster never picks them up. It's quiet, since dev runs it on every `dev up`.
met() {
  # CI runs `dev up` for its tools, but never needs a cluster.
  [[ -n ${CI:-} ]] && return 0

  kind get clusters 2>/dev/null | grep -qx "$cluster" &&
    docker port "$cluster-control-plane" 30943 >/dev/null 2>&1 &&
    [[ "$(docker inspect -f '{{.State.Running}}' "$reg_name" 2>/dev/null)" == true ]] &&
    [[ "$(docker inspect -f '{{json .NetworkSettings.Networks.kind}}' "$reg_name" 2>/dev/null)" != null ]] &&
    docker exec "$cluster-control-plane" test -f "$reg_hosts_dir/hosts.toml" 2>/dev/null &&
    kc -n kube-public get configmap local-registry-hosting >/dev/null 2>&1 &&
    kc -n cert-manager wait --for=condition=Available deployment --all --timeout=5s >/dev/null 2>&1 &&
    kc -n "$ns" wait --for=condition=Ready certificate --all --timeout=5s >/dev/null 2>&1 &&
    kc -n "$ns" get secret devoidc-signing-key >/dev/null 2>&1 &&
    kc -n "$ns" wait --for=condition=Available deployment/temporal --timeout=5s >/dev/null 2>&1 &&
    kc -n "$ns" wait --for=condition=Available deployment/postgres --timeout=5s >/dev/null 2>&1 &&
    kc -n "$ns" get secret dex-database >/dev/null 2>&1 &&
    kc -n "$ns" get secret platform-client >/dev/null 2>&1 &&
    [[ -f $certs_dir/root.pem && -f $certs_dir/client.pem && -f $certs_dir/client-key.pem ]] &&
    [[ -f $certs_dir/dex-api-client.pem && -f $certs_dir/dex-api-client-key.pem && -f $certs_dir/dex-api-ca.pem ]]
}

up() {
  if kind get clusters 2>/dev/null | grep -qx "$cluster"; then
    # kind only applies port mappings at creation, so a cluster from before the data plane can't expose it (and its old
    # tmprl-server Service still holds the control plane's NodePort).
    if ! docker port "$cluster-control-plane" 30943 >/dev/null 2>&1; then
      echo "error: cluster \"$cluster\" predates the data plane's port mapping; recreate it: dev down && dev up" >&2
      exit 1
    fi
  else
    kind create cluster --config hack/cluster/kind.yaml
  fi

  ensure_registry

  helm upgrade --install cert-manager oci://quay.io/jetstack/charts/cert-manager \
    --kube-context "$context" --namespace cert-manager --create-namespace \
    --version "$cert_manager_version" --set crds.enabled=true --wait

  kc apply -k hack/cluster/infra
  ensure_signing_key

  kc -n "$ns" wait --for=condition=Ready certificate --all --timeout=2m
  kc -n "$ns" rollout status deployment/temporal --timeout=3m
  kc -n "$ns" rollout status deployment/postgres --timeout=3m

  mkdir -p "$certs_dir"
  export_secret dev-root-ca tls.crt "$certs_dir/root.pem" 644
  export_secret dev-client-tls tls.crt "$certs_dir/client.pem" 644
  export_secret dev-client-tls tls.key "$certs_dir/client-key.pem" 600
  # The control plane's client cert for Dex's gRPC API, used by `dev dex-api`.
  export_secret dex-api-client-tls tls.crt "$certs_dir/dex-api-client.pem" 644
  export_secret dex-api-client-tls tls.key "$certs_dir/dex-api-client-key.pem" 600
  export_secret dex-api-client-tls ca.crt "$certs_dir/dex-api-ca.pem" 644

  cat <<EOF

cluster "$cluster" is up. Run \`dev tilt\` to deploy and live-update our services:
  control plane   https://localhost:18443   (users: dev curl-admin ...)
  data plane      https://localhost:19443   (service accounts: dev curl ..., dev curl-sa ...)
  temporal        localhost:7233, UI at http://localhost:8233
  dex API         dev dex-api https://localhost:15557/api.Dex/ListConnectors

The platform signs in through the broker Dex at the upstream Dex as
platform-admin@example.com (password "password").

Postgres keeps its data in an emptyDir, so a restart (or a postgres.yaml change
on an existing cluster, whose init script only runs on an empty database)
wipes it. Reset it the same way after the control plane's stored state changes
shape (such as identity providers moving into Dex). To recover, restart
Postgres, then Dex, which only creates its tables at startup, then Tilt, so
the control plane's migrations and bootstrap run again:
  kubectl --context $context -n $ns rollout restart deployment/postgres
  kubectl --context $context -n $ns rollout restart deployment/dex
EOF
}

down() {
  kind delete cluster --name "$cluster"
  docker rm -f "$reg_name" >/dev/null 2>&1 || true
  rm -rf "$certs_dir"
}

case "${1:-}" in
  met) met ;;
  up) up ;;
  down) down ;;
  *)
    echo "usage: scripts/dev-cluster.sh met|up|down" >&2
    exit 2
    ;;
esac
