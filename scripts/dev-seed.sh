#!/usr/bin/env bash
# Seeds the kind cluster's control plane with the dev account, backing
# `dev seed`: as a global admin, it creates an account named "Dev account" and
# its connector to the upstream Dex (hack/cluster/app/upstream-dex.yaml)
# through identityadmin.v1.IdentityAdminService, with groups=tmprl-owners
# granting account admin. The server assigns both IDs, so it records them in
# $CLUSTER_CERTS_DIR/devacct.env (default hack/cluster/.certs), where
# `dev token --account devacct` finds them, and prints the account's ID. Needs
# `dev up` and `dev tilt`.
#
#   scripts/dev-seed.sh [addr]
#
# Safe to re-run: when devacct.env names an account and connector the control
# plane still has, it only prints the account's ID.
set -euo pipefail

addr="${1:-https://localhost:18443}"
dir="${CLUSTER_CERTS_DIR:-hack/cluster/.certs}"
env_file="$dir/devacct.env"

# The upstream Dex's issuer and the client the broker signs in through there.
issuer="https://upstream-dex.localtest.me:25554"
client_id="tmprl-broker"
client_secret="dev-broker-secret"

if [[ ! -f $dir/root.pem ]]; then
  echo "error: no cluster certs in $dir; run \`dev up\` (and \`dev tilt\` for the services) first" >&2
  exit 1
fi

admin="$(scripts/dev-token.sh --account platform)"

# call <service/method>: calls the control plane as the global admin with the
# request JSON on stdin.
call() {
  buf curl --protocol grpc --cacert "$dir/root.pem" -H "Authorization: Bearer $admin" --reflect-header '*' \
    -d @- "$addr/$1"
}

if [[ -f $env_file ]]; then
  # shellcheck source=/dev/null
  source "$env_file"
  req="$(jq -n --arg acct "${DEVACCT_ID:-}" --arg id "${DEVACCT_CONNECTOR:-}" '{accountId: $acct, id: $id}')"
  if out="$(call identityadmin.v1.IdentityAdminService/GetProvider <<<"$req" 2>&1)"; then
    # GetProvider still finds the connector of a deleted account, whose
    # tokens the control plane rejects, so make sure the account works too.
    owner="$(scripts/dev-token.sh --account devacct --user owner)"
    if ! out="$(buf curl --protocol grpc --cacert "$dir/root.pem" -H "Authorization: Bearer $owner" \
      --reflect-header '*' -d '{}' "$addr/identity.v1.IdentityService/ListProviders" 2>&1)"; then
      echo "error: the dev account $DEVACCT_ID in $env_file exists, but its owner can't call the control plane:" >&2
      echo "$out" >&2
      echo "hint: if it was deleted, restore it with \`dev curl-admin -d '{\"id\": \"$DEVACCT_ID\"}'" \
        "https://localhost:18443/accounts.v1.AccountsService/Undelete\`, or remove $env_file to seed a new one" >&2
      exit 1
    fi
    echo "$DEVACCT_ID"
    exit 0
  fi
  # Only a dev account that's gone is seeded again. Anything else could mean
  # it still exists, and seeding would leave a second one behind.
  if ! grep -q '"code": *"not_found"' <<<"$out"; then
    echo "error: checking the dev account in $env_file failed:" >&2
    echo "$out" >&2
    exit 1
  fi
  echo "the dev account in $env_file is gone; seeding a new one" >&2
fi

id="$(call accounts.v1.AccountsService/Create <<<'{"name": "Dev account"}' | jq -r '.account.id // empty')"
if [[ -z $id ]]; then
  echo "error: the control plane's AccountsService/Create response has no account ID" >&2
  exit 1
fi

req="$(jq -n --arg acct "$id" --arg issuer "$issuer" --arg client "$client_id" --arg secret "$client_secret" '{
  accountId: $acct,
  spec: {
    name: "Dev upstream",
    oidc: {issuer: $issuer, clientId: $client, clientSecret: $secret, insecureEnableGroups: true,
      scopes: ["profile", "email", "groups"]},
    roleClaims: [{name: "groups", value: "tmprl-owners", role: "ROLE_ADMIN"}]
  }
}')"
if ! out="$(call identityadmin.v1.IdentityAdminService/CreateProvider <<<"$req" 2>&1)"; then
  echo "error: creating the dev account's connector failed:" >&2
  echo "$out" >&2
  # Don't leave an account without a connector behind for the next run to
  # duplicate.
  call accounts.v1.AccountsService/Delete <<<"$(jq -n --arg id "$id" '{id: $id}')" >/dev/null
  echo "deleted account $id" >&2
  exit 1
fi
connector="$(jq -r '.provider.id // empty' <<<"$out")"
if [[ -z $connector ]]; then
  echo "error: the control plane's CreateProvider response for account $id has no provider ID:" >&2
  echo "$out" >&2
  exit 1
fi

(
  umask 077
  printf 'DEVACCT_ID=%s\nDEVACCT_CONNECTOR=%s\n' "$id" "$connector" >"$env_file"
)
chmod 600 "$env_file"
echo "$id"
