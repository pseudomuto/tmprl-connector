#!/usr/bin/env bash
# Prints an ID token from the kind cluster's broker Dex, backing `dev token`
# and the helpers that call the control plane. Needs `dev up` and `dev tilt`,
# and `dev seed` for the dev account.
#
#   scripts/dev-token.sh --account platform [--user platform-admin]   a global admin
#   scripts/dev-token.sh --account devacct [--user owner]             a devacct account admin
#   scripts/dev-token.sh --account devacct --user member              a devacct member
#
# It signs the user in at the upstream Dex (hack/cluster/app/upstream-dex.yaml)
# with the password grant, then trades that ID token at the broker for one
# issued to the account's Dex client (acct-<account-id>) through the account's
# connector, the same token exchange a CLI would do. Account clients are
# public, so the exchange sends no secret. It asks for federated:id, without
# which Dex leaves out federated_claims and the control plane rejects the
# token.
#
# Only the token goes to stdout. Never use these tokens outside local dev.
set -euo pipefail

usage="usage: scripts/dev-token.sh --account platform|devacct [--user platform-admin|owner|member]"

account=""
user=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --account)
      account="${2:?$usage}"
      shift 2
      ;;
    --user)
      user="${2:?$usage}"
      shift 2
      ;;
    *)
      echo "error: unknown argument \"$1\"" >&2
      echo "$usage" >&2
      exit 2
      ;;
  esac
done

dir="${CLUSTER_CERTS_DIR:-hack/cluster/.certs}"
if [[ ! -f $dir/root.pem ]]; then
  echo "error: no cluster certs in $dir; run \`dev up\` (and \`dev tilt\` for the services) first" >&2
  exit 1
fi

case "$account" in
  platform)
    account_id="platform"
    connector="platform.bootstrap"
    user="${user:-platform-admin}"
    ;;
  devacct)
    # Written by `dev seed`: the server assigns both IDs.
    if [[ ! -f $dir/devacct.env ]]; then
      echo "error: no dev account in $dir/devacct.env; run \`dev seed\` first" >&2
      exit 1
    fi
    # shellcheck source=/dev/null
    source "$dir/devacct.env"
    account_id="${DEVACCT_ID:?DEVACCT_ID missing from $dir/devacct.env; run \`dev seed\` again}"
    connector="${DEVACCT_CONNECTOR:?DEVACCT_CONNECTOR missing from $dir/devacct.env; run \`dev seed\` again}"
    user="${user:-owner}"
    ;;
  *)
    echo "error: --account must be platform or devacct, got \"$account\"" >&2
    echo "$usage" >&2
    exit 2
    ;;
esac

# The upstream Dex's static users (hack/cluster/app/upstream-dex.yaml).
case "$user" in
  platform-admin) email="platform-admin@example.com" ;;
  owner) email="owner@devacct.example.com" ;;
  member) email="member@devacct.example.com" ;;
  *)
    echo "error: --user must be platform-admin, owner, or member, got \"$user\"" >&2
    exit 2
    ;;
esac

upstream_port=15554
broker_port=15556
pids=()
trap 'kill "${pids[@]}" 2>/dev/null || true' EXIT

# forward <service> <service port> <local port>: port-forwards to the
# service's https port and waits for it to accept connections.
forward() {
  kubectl --context kind-tmprl-connector -n tmprl-system port-forward "svc/$1" "$3:$2" >/dev/null &
  local pf=$!
  pids+=("$pf")

  for _ in $(seq 1 20); do
    if ! kill -0 "$pf" 2>/dev/null; then
      echo "error: kubectl port-forward to svc/$1 exited; is it running (\`dev tilt\`) and is port $3 free?" >&2
      exit 1
    fi
    if (exec 3<>"/dev/tcp/127.0.0.1/$3") 2>/dev/null; then
      return
    fi
    sleep 0.5
  done
  echo "error: localhost:$3 (svc/$1) didn't accept connections within 10s" >&2
  exit 1
}

forward upstream-dex 25554 "$upstream_port"
forward dex 5554 "$broker_port"

# post <what> <hint> <curl args...>: POSTs a token request and prints the
# response, or prints the response body and the hint to stderr and fails.
post() {
  local what="$1" hint="$2" resp
  shift 2
  if ! resp="$(curl --silent --show-error --fail-with-body --cacert "$dir/root.pem" "$@")"; then
    echo "error: $what failed:" >&2
    echo "$resp" >&2
    echo "hint: $hint" >&2
    exit 1
  fi
  echo "$resp"
}

# The upstream's tmprl-broker client is the one the connectors sign in
# through, so its ID token's audience is what they verify. Dex's OIDC
# connector rejects a subject token without a name claim, which the upstream
# only adds for the profile scope.
upstream="$(post "the password grant at the upstream Dex" \
  "check $email is a static user in hack/cluster/app/upstream-dex.yaml" \
  --user tmprl-broker:dev-broker-secret \
  --data-urlencode grant_type=password \
  --data-urlencode "username=$email" \
  --data-urlencode password=password \
  --data-urlencode "scope=openid profile email groups" \
  "https://localhost:$upstream_port/token")"
id_token="$(jq -r '.id_token // empty' <<<"$upstream")"
if [[ -z $id_token ]]; then
  echo "error: the upstream Dex's response has no id_token" >&2
  exit 1
fi

# The subject token goes through stdin, so it never shows up in ps. printf
# rather than a here-string, which would add a newline to it.
broker="$(printf '%s' "$id_token" | post "the token exchange at the broker Dex" \
  "a user without the connector's required role claim is rejected; otherwise check $connector exists (\`dev dex-api https://localhost:15557/api.Dex/ListConnectors\`)" \
  --data-urlencode grant_type=urn:ietf:params:oauth:grant-type:token-exchange \
  --data-urlencode "client_id=acct-$account_id" \
  --data-urlencode "connector_id=$connector" \
  --data-urlencode subject_token@- \
  --data-urlencode subject_token_type=urn:ietf:params:oauth:token-type:id_token \
  --data-urlencode requested_token_type=urn:ietf:params:oauth:token-type:id_token \
  --data-urlencode "scope=openid federated:id groups email" \
  "https://localhost:$broker_port/auth/token")"

# Dex returns the requested token in access_token for a token exchange.
token="$(jq -r '.access_token // empty' <<<"$broker")"
if [[ -z $token ]]; then
  echo "error: the broker Dex's response has no access_token" >&2
  exit 1
fi
echo "$token"
