#!/usr/bin/env bash
# Manages a local kind cluster running the whole stack: cert-manager, the control plane and data plane servers, the dev
# OIDC issuers (hack/devoidc), a Temporal dev server, and the operator (charts/tmprl-connector). Manifests live in
# hack/cluster/.
#
#   scripts/dev-cluster.sh up     create the cluster if needed, then build, load, and (re)deploy everything
#   scripts/dev-cluster.sh down   delete the cluster and the exported certs
#
# `up` is idempotent: run it again after a code change to rebuild the images and restart both planes, devoidc, and the
# operator. The Temporal dev server is left alone, so its in-memory state survives. It finishes by exporting the root CA
# and the dev-client cert into $CLUSTER_CERTS_DIR (default hack/cluster/.certs) for `dev curl --cluster`.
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

build_images() {
  local args=(
    --build-arg VERSION="$(git describe --tags --always --dirty)"
    --build-arg COMMIT="$(git rev-parse HEAD)"
    --build-arg BUILD_TIME="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  )
  docker build "${args[@]}" --target operator -t tmprl-connector:dev .
  docker build "${args[@]}" --target controlplane -t tmprl-controlplane:dev .
  docker build "${args[@]}" --target dataplane -t tmprl-dataplane:dev .
  docker build "${args[@]}" --target devoidc -t tmprl-devoidc:dev .
  kind load docker-image --name "$cluster" \
    tmprl-connector:dev tmprl-controlplane:dev tmprl-dataplane:dev tmprl-devoidc:dev
}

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

up() {
  if kind get clusters 2>/dev/null | grep -qx "$cluster"; then
    existed=true
    # kind only applies port mappings at creation, so a cluster from before the data plane can't expose it (and its old
    # tmprl-server Service still holds the control plane's NodePort).
    if ! docker port "$cluster-control-plane" 30943 >/dev/null 2>&1; then
      echo "error: cluster \"$cluster\" predates the data plane's port mapping; recreate it:" >&2
      echo "  dev cluster:down && dev cluster:up" >&2
      exit 1
    fi
  else
    existed=false
    kind create cluster --config hack/cluster/kind.yaml
  fi

  helm upgrade --install cert-manager oci://quay.io/jetstack/charts/cert-manager \
    --kube-context "$context" --namespace cert-manager --create-namespace \
    --version "$cert_manager_version" --set crds.enabled=true --wait

  build_images

  kc apply -f hack/cluster/namespace.yaml
  ensure_signing_key
  kc apply -k hack/cluster

  helm upgrade --install tmprl-connector charts/tmprl-connector \
    --kube-context "$context" --namespace "$ns" \
    --set image.tag=dev --set image.pullPolicy=IfNotPresent --wait
  kc apply -f config/samples/site.yaml

  # Same :dev tag, new image: only a restart picks it up.
  if [[ $existed == true ]]; then
    kc -n "$ns" rollout restart \
      deployment/tmprl-controlplane deployment/tmprl-dataplane deployment/devoidc deployment/tmprl-connector
  fi

  kc -n "$ns" wait --for=condition=Ready certificate --all --timeout=2m
  for d in tmprl-controlplane tmprl-dataplane devoidc temporal tmprl-connector; do
    kc -n "$ns" rollout status "deployment/$d" --timeout=3m
  done

  mkdir -p "$certs_dir"
  export_secret dev-root-ca tls.crt "$certs_dir/root.pem" 644
  export_secret dev-client-tls tls.crt "$certs_dir/client.pem" 644
  export_secret dev-client-tls tls.key "$certs_dir/client-key.pem" 600

  cat <<EOF

cluster "$cluster" is up:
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
  up) up ;;
  down) down ;;
  *)
    echo "usage: scripts/dev-cluster.sh up|down" >&2
    exit 2
    ;;
esac
