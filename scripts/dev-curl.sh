#!/usr/bin/env bash
# Calls an API server with buf curl, backing `dev curl`, `dev curl-sa`, and `dev curl-admin`.
#
#   scripts/dev-curl.sh client [--cluster] <buf curl args...>   data plane, as devacct/dev-client with its mTLS cert
#   scripts/dev-curl.sh sa     [--cluster] <buf curl args...>   data plane, as devacct/dev-client with a service account
#                                                              assertion signed by its cert's key and no client cert
#   scripts/dev-curl.sh admin  [--cluster] <buf curl args...>   control plane, as a global admin with a platform token
#
# Without --cluster it uses the dev certs in $CERTS_DIR (default hack/.certs, made by scripts/dev-certs.sh) and mints
# tokens locally, for a server from `dev start`. With --cluster it uses the certs `dev up` exported to
# $CLUSTER_CERTS_DIR (default hack/cluster/.certs) and mints tokens inside the kind cluster's devoidc pod. --cluster
# may appear anywhere in the args and is not passed on to buf curl. The server URL is always yours to pass.
set -euo pipefail

mode="${1:?usage: scripts/dev-curl.sh client|sa|admin [--cluster] <buf curl args...>}"
shift

dir="${CERTS_DIR:-hack/.certs}"
cluster=false
args=()
for arg in "$@"; do
  if [[ $arg == --cluster ]]; then
    cluster=true
  else
    args+=("$arg")
  fi
done

if [[ $cluster == true ]]; then
  dir="${CLUSTER_CERTS_DIR:-hack/cluster/.certs}"
  if [[ ! -f $dir/root.pem ]]; then
    echo "error: no cluster certs in $dir; run \`dev up\` (and \`dev tilt\` for the services) first" >&2
    exit 1
  fi
elif [[ ! -f $dir/issuing-ca.pem ]]; then
  scripts/dev-certs.sh "$dir"
fi

case "$mode" in
  client)
    exec buf curl --protocol grpc --cacert "$dir/root.pem" --cert "$dir/client.pem" --key "$dir/client-key.pem" \
      ${args[@]+"${args[@]}"}
    ;;
  sa)
    # Must match the server's --sa-assertion-audience: its URL as clients see it.
    if [[ $cluster == true ]]; then
      aud="https://localhost:19443"
    else
      aud="https://localhost:9443"
    fi
    token="$(go run ./hack/devassertion --cert "$dir/client.pem" --key "$dir/client-key.pem" --aud "$aud")"
    # --reflect-header sends the token with buf's reflection requests too, which also need auth.
    exec buf curl --protocol grpc --cacert "$dir/root.pem" -H "Authorization: Bearer $token" --reflect-header '*' \
      ${args[@]+"${args[@]}"}
    ;;
  admin)
    if [[ $cluster == true ]]; then
      token="$(kubectl --context kind-tmprl-connector -n tmprl-system exec deploy/devoidc -- \
        /devoidc mint --dir /etc/devoidc --issuer platform --base-url https://devoidc.tmprl-system.svc:8444)"
    else
      token="$(go run ./hack/devoidc mint --dir "$dir" --issuer platform)"
    fi
    # --reflect-header sends the token with buf's reflection requests too, which also need auth.
    exec buf curl --protocol grpc --cacert "$dir/root.pem" -H "Authorization: Bearer $token" --reflect-header '*' \
      ${args[@]+"${args[@]}"}
    ;;
  *)
    echo "error: mode must be client, sa, or admin, got \"$mode\"" >&2
    exit 2
    ;;
esac
