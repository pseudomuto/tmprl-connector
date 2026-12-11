#!/usr/bin/env bash
# Manages the local kind cluster's static infrastructure, backing the kind cluster dependency in dev.yaml: the cluster
# itself, a local image registry, cert-manager, and hack/cluster/infra (the namespace, the throwaway PKI, a Temporal
# dev server, the control plane's Postgres, and the platform connector's client secret). Our own services (both API
# planes and the operator) are deployed and kept up to date by Tilt instead (see the Tiltfile and `dev tilt`).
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

# The upstream Dex is named upstream-dex.localtest.me, which public DNS resolves to 127.0.0.1 for the host (where kind
# maps port 25554 to it). In the cluster, CoreDNS rewrites it to the Service, so the same issuer URL works in both.
upstream_host="upstream-dex.localtest.me"
upstream_rewrite="rewrite name $upstream_host upstream-dex.$ns.svc.cluster.local"

kc() { kubectl --context "$context" "$@"; }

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

# has_dns_rewrite reports whether the Corefile on stdin already has the upstream Dex rewrite, whatever its
# indentation.
has_dns_rewrite() {
  # Not -q: it exits at the first match, which can SIGPIPE a writer upstream of us under pipefail.
  grep "^[[:space:]]*rewrite name $upstream_host " >/dev/null
}

# ensure_dns_rewrite adds $upstream_rewrite to CoreDNS's Corefile and restarts CoreDNS, only when the line is
# missing, so it's safe on every `dev up`. The plugin order is fixed at build time, so the line can go anywhere in
# the server block; it goes right before the kubernetes plugin, at that line's indentation.
ensure_dns_rewrite() {
  local corefile patched
  corefile="$(kc -n kube-system get configmap coredns -o jsonpath='{.data.Corefile}')"
  if has_dns_rewrite <<<"$corefile"; then
    return
  fi

  # $(...) strips the Corefile's trailing newline, so the awk output (which ends every line with one) restores it.
  patched="$(awk -v rewrite="$upstream_rewrite" '
    /^[[:space:]]*kubernetes / && !done {
      match($0, /^[[:space:]]*/)
      print substr($0, 1, RLENGTH) rewrite
      done = 1
    }
    { print }
  ' <<<"$corefile"; printf x)"
  patched="${patched%x}"
  if ! has_dns_rewrite <<<"$patched"; then
    echo "error: no kubernetes plugin in CoreDNS's Corefile to add \"$upstream_rewrite\" before; add it by hand" >&2
    exit 1
  fi
  kc -n kube-system patch configmap coredns --type merge -p "$(jq -n --arg c "$patched" '{data: {Corefile: $c}}')"
  kc -n kube-system rollout restart deployment/coredns
  kc -n kube-system rollout status deployment/coredns --timeout=2m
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

# prometheus_config deployed|wanted prints the name of the Prometheus ConfigMap the cluster's Deployment mounts, or
# the one hack/cluster/infra generates now. The name carries a hash of prometheus.yml, so they differ exactly when
# the config changed since the last `up`, which a running Prometheus would never pick up on its own.
prometheus_config() {
  case $1 in
    deployed)
      kc -n "$ns" get deployment prometheus \
        -o jsonpath='{.spec.template.spec.volumes[?(@.name=="config")].configMap.name}' 2>/dev/null
      ;;
    wanted) kubectl kustomize hack/cluster/infra | awk '/^  name: prometheus-[a-z0-9]+$/ { print $2; exit }' ;;
  esac
}

# prune_prometheus_configs deletes every Prometheus ConfigMap but the one hack/cluster/infra generates now: each
# config change leaves the previous hashed one behind, and clusters from before the config was generated still have a
# plain prometheus ConfigMap.
prune_prometheus_configs() {
  local wanted cm
  wanted="$(prometheus_config wanted)"
  for cm in $(kc -n "$ns" get configmap -o name | grep -E '^configmap/prometheus(-[a-z0-9]+)?$'); do
    [[ $cm == "configmap/$wanted" ]] || kc -n "$ns" delete "$cm"
  done
}

# met reports whether the infrastructure is up: the cluster (with the data plane's and auth listener's port mappings,
# and CoreDNS's rewrite for the upstream Dex), the registry, cert-manager, the PKI, Temporal, Prometheus (running the
# current prometheus.yml), Postgres (with Dex's database Secret), the platform client Secret, and the exported certs.
# `certificate --all` can't tell that a newly added Certificate was never applied, so new exported certs and Secrets
# must be checked here too, or an existing cluster never picks them up. It's quiet, since dev runs it on every `dev up`.
met() {
  # CI runs `dev up` for its tools, but never needs a cluster.
  [[ -n ${CI:-} ]] && return 0

  kind get clusters 2>/dev/null | grep -qx "$cluster" &&
    docker port "$cluster-control-plane" 30943 >/dev/null 2>&1 &&
    docker port "$cluster-control-plane" 30444 >/dev/null 2>&1 &&
    docker port "$cluster-control-plane" 30554 >/dev/null 2>&1 &&
    kc -n kube-system get configmap coredns -o jsonpath='{.data.Corefile}' 2>/dev/null | has_dns_rewrite &&
    [[ "$(docker inspect -f '{{.State.Running}}' "$reg_name" 2>/dev/null)" == true ]] &&
    [[ "$(docker inspect -f '{{json .NetworkSettings.Networks.kind}}' "$reg_name" 2>/dev/null)" != null ]] &&
    docker exec "$cluster-control-plane" test -f "$reg_hosts_dir/hosts.toml" 2>/dev/null &&
    kc -n kube-public get configmap local-registry-hosting >/dev/null 2>&1 &&
    kc -n cert-manager wait --for=condition=Available deployment --all --timeout=5s >/dev/null 2>&1 &&
    kc -n "$ns" wait --for=condition=Ready certificate --all --timeout=5s >/dev/null 2>&1 &&
    kc -n "$ns" wait --for=condition=Available deployment/temporal --timeout=5s >/dev/null 2>&1 &&
    kc -n "$ns" wait --for=condition=Available deployment/prometheus --timeout=5s >/dev/null 2>&1 &&
    [[ "$(prometheus_config deployed)" == "$(prometheus_config wanted)" ]] &&
    kc -n "$ns" wait --for=condition=Available deployment/postgres --timeout=5s >/dev/null 2>&1 &&
    kc -n "$ns" get secret dex-database >/dev/null 2>&1 &&
    kc -n "$ns" get secret platform-client >/dev/null 2>&1 &&
    [[ -f $certs_dir/root.pem && -f $certs_dir/client.pem && -f $certs_dir/client-key.pem ]] &&
    [[ -f $certs_dir/dex-api-client.pem && -f $certs_dir/dex-api-client-key.pem && -f $certs_dir/dex-api-ca.pem ]]
}

up() {
  if kind get clusters 2>/dev/null | grep -qx "$cluster"; then
    # kind only applies port mappings at creation, so a cluster from before the data plane can't expose it (and its old
    # tmprl-server Service still holds the control plane's NodePort), and one from before login moved to the control
    # plane's auth listener can't expose that or the upstream Dex.
    if ! docker port "$cluster-control-plane" 30943 >/dev/null 2>&1 ||
      ! docker port "$cluster-control-plane" 30444 >/dev/null 2>&1 ||
      ! docker port "$cluster-control-plane" 30554 >/dev/null 2>&1; then
      echo "error: cluster \"$cluster\" predates the data plane's, auth listener's, or upstream Dex's port mapping;" \
        "recreate it: dev down && dev up" >&2
      exit 1
    fi
  else
    kind create cluster --config hack/cluster/kind.yaml
  fi

  ensure_registry
  ensure_dns_rewrite

  helm upgrade --install cert-manager oci://quay.io/jetstack/charts/cert-manager \
    --kube-context "$context" --namespace cert-manager --create-namespace \
    --version "$cert_manager_version" --set crds.enabled=true --wait

  kc apply -k hack/cluster/infra
  prune_prometheus_configs

  kc -n "$ns" wait --for=condition=Ready certificate --all --timeout=2m
  kc -n "$ns" rollout status deployment/temporal --timeout=3m
  kc -n "$ns" rollout status deployment/postgres --timeout=3m
  kc -n "$ns" rollout status deployment/prometheus --timeout=3m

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
  control plane auth  https://localhost:18444  (login; proxies Dex under /auth)
  data plane      https://localhost:19443   (sites: dev curl ..., dev curl-sa ...)
  upstream Dex    https://upstream-dex.localtest.me:25554  (needs network for DNS)
  temporal        localhost:7233, UI at http://localhost:8233
  site temporal   from \`dev tilt\`, in the site-temporal namespace; reach it with
                  kubectl --context $context -n site-temporal port-forward svc/site-temporal-frontend 17233:7233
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
