#!/usr/bin/env bash
# Manages the local kind cluster's static infrastructure, backing the kind cluster dependency in dev.yaml: the cluster
# itself, cert-manager, and hack/cluster/infra (the namespace, the throwaway PKI, and a Temporal dev server). Our own
# services (both API planes, the dev OIDC issuers, and the operator) are deployed and kept up to date by Tilt instead
# (see the Tiltfile and `dev tilt`).
#
#   scripts/dev-cluster.sh met    exit 0 when everything below is in place (always, in CI, which never needs a cluster)
#   scripts/dev-cluster.sh up     create the cluster if needed and apply the infrastructure; idempotent
#   scripts/dev-cluster.sh down   delete the cluster and the exported certs
#
# `up` finishes by exporting the root CA and the dev-client cert into $CLUSTER_CERTS_DIR (default hack/cluster/.certs)
# for `dev curl --cluster`.
#
# Every kubectl and helm call is pinned to the kind context, so this never touches whatever cluster is current.
# Never use any of this outside local dev.
set -euo pipefail

cluster="tmprl-connector"
context="kind-$cluster"
ns="tmprl-system"
cert_manager_version="v1.21.3"
certs_dir="${CLUSTER_CERTS_DIR:-hack/cluster/.certs}"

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

# met reports whether the infrastructure is up: the cluster (with the data plane's port mapping), cert-manager, the
# PKI, the signing key, Temporal, and the exported certs. It's quiet, since dev runs it on every `dev up`.
met() {
  # CI runs `dev up` for its tools, but never needs a cluster.
  [[ -n ${CI:-} ]] && return 0

  kind get clusters 2>/dev/null | grep -qx "$cluster" &&
    docker port "$cluster-control-plane" 30943 >/dev/null 2>&1 &&
    kc -n cert-manager wait --for=condition=Available deployment --all --timeout=5s >/dev/null 2>&1 &&
    kc -n "$ns" wait --for=condition=Ready certificate --all --timeout=5s >/dev/null 2>&1 &&
    kc -n "$ns" get secret devoidc-signing-key >/dev/null 2>&1 &&
    kc -n "$ns" wait --for=condition=Available deployment/temporal --timeout=5s >/dev/null 2>&1 &&
    [[ -f $certs_dir/root.pem && -f $certs_dir/client.pem && -f $certs_dir/client-key.pem ]]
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

  helm upgrade --install cert-manager oci://quay.io/jetstack/charts/cert-manager \
    --kube-context "$context" --namespace cert-manager --create-namespace \
    --version "$cert_manager_version" --set crds.enabled=true --wait

  kc apply -k hack/cluster/infra
  ensure_signing_key

  kc -n "$ns" wait --for=condition=Ready certificate --all --timeout=2m
  kc -n "$ns" rollout status deployment/temporal --timeout=3m

  mkdir -p "$certs_dir"
  export_secret dev-root-ca tls.crt "$certs_dir/root.pem" 644
  export_secret dev-client-tls tls.crt "$certs_dir/client.pem" 644
  export_secret dev-client-tls tls.key "$certs_dir/client-key.pem" 600

  cat <<EOF

cluster "$cluster" is up. Run \`dev tilt\` to deploy and live-update our services:
  control plane   https://localhost:18443   (users: dev curl-admin --cluster ...)
  data plane      https://localhost:19443   (service accounts: dev curl --cluster ..., dev curl-sa --cluster ...)
  temporal        localhost:7233, UI at http://localhost:8233
EOF
}

down() {
  kind delete cluster --name "$cluster"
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
