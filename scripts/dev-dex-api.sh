#!/usr/bin/env bash
# Calls the broker Dex's gRPC API in the kind cluster with buf curl, backing
# `dev dex-api`. Needs `dev up` (which exports the certs to $CLUSTER_CERTS_DIR,
# default hack/cluster/.certs) and `dev tilt`.
#
#   scripts/dev-dex-api.sh <buf curl args...>
#   e.g. scripts/dev-dex-api.sh https://localhost:15557/api.Dex/ListConnectors
#
# It authenticates with the control plane's client cert (dex-api-client). The
# API port is only reachable from the control plane's pods, so it goes through
# a port-forward to localhost:15557, which bypasses the NetworkPolicy but not
# mTLS.
set -euo pipefail

dir="${CLUSTER_CERTS_DIR:-hack/cluster/.certs}"
if [[ ! -f $dir/dex-api-client.pem ]]; then
  echo "error: no Dex API client cert in $dir; run \`dev up\` (and \`dev tilt\` for Dex) first" >&2
  exit 1
fi

port=15557
kubectl --context kind-tmprl-connector -n tmprl-system port-forward svc/dex "$port:5557" >/dev/null &
pf=$!
trap 'kill "$pf" 2>/dev/null || true' EXIT

# Wait for the port-forward to accept connections.
for _ in $(seq 1 20); do
  if ! kill -0 "$pf" 2>/dev/null; then
    echo "error: kubectl port-forward to svc/dex exited; is the dex release running (\`dev tilt\`)?" >&2
    exit 1
  fi
  if (exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null; then
    break
  fi
  sleep 0.5
done
if ! (exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null; then
  echo "error: localhost:$port didn't accept connections within 10s" >&2
  exit 1
fi

buf curl --protocol grpc --cacert "$dir/dex-api-ca.pem" --cert "$dir/dex-api-client.pem" \
  --key "$dir/dex-api-client-key.pem" "$@"
