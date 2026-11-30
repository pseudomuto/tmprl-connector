#!/usr/bin/env bash
# Calls an API server in the kind cluster with buf curl, backing `dev curl`, `dev curl-sa`, and `dev curl-admin`.
# Needs `dev up` (which exports the certs to $CLUSTER_CERTS_DIR, default hack/cluster/.certs) and `dev tilt`.
#
#   scripts/dev-curl.sh client <buf curl args...>   data plane, as devacct/dev-client with its mTLS cert
#   scripts/dev-curl.sh sa     <buf curl args...>   data plane, as devacct/dev-client with a service account assertion
#                                                  signed by its cert's key and no client cert
#   scripts/dev-curl.sh admin  <buf curl args...>   control plane, as a global admin with a platform token
#
# The server URL is always yours to pass: https://localhost:19443 for the data plane, https://localhost:18443 for the
# control plane.
set -euo pipefail

mode="${1:?usage: scripts/dev-curl.sh client|sa|admin <buf curl args...>}"
shift

dir="${CLUSTER_CERTS_DIR:-hack/cluster/.certs}"
if [[ ! -f $dir/root.pem ]]; then
  echo "error: no cluster certs in $dir; run \`dev up\` (and \`dev tilt\` for the services) first" >&2
  exit 1
fi

case "$mode" in
  client)
    exec buf curl --protocol grpc --cacert "$dir/root.pem" --cert "$dir/client.pem" --key "$dir/client-key.pem" "$@"
    ;;
  sa)
    # Must match the data plane's --sa-assertion-audience: its URL as clients see it.
    token="$(go run ./hack/devassertion --cert "$dir/client.pem" --key "$dir/client-key.pem" \
      --aud https://localhost:19443)"
    # --reflect-header sends the token with buf's reflection requests too, which also need auth.
    exec buf curl --protocol grpc --cacert "$dir/root.pem" -H "Authorization: Bearer $token" --reflect-header '*' "$@"
    ;;
  admin)
    token="$(scripts/dev-token.sh --account platform)"
    exec buf curl --protocol grpc --cacert "$dir/root.pem" -H "Authorization: Bearer $token" --reflect-header '*' "$@"
    ;;
  *)
    echo "error: mode must be client, sa, or admin, got \"$mode\"" >&2
    exit 2
    ;;
esac
