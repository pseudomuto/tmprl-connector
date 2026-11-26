#!/usr/bin/env bash
# Seeds the kind cluster's control plane with the dev account, backing `dev seed`: as a global admin, it creates an
# account named "Dev account" and registers devoidc's /devacct issuer for it through
# identityadmin.v1.IdentityAdminService, with groups=tmprl-owners granting account admin. Account IDs are assigned by
# the server, so it prints the one it got. Needs `dev up` and `dev tilt`.
#
#   scripts/dev-seed.sh [addr]
#
# Safe to re-run. It first asks the control plane, as a devacct account admin, which account the issuer belongs to,
# and only prints that account's ID when there is one. The control plane reloads its providers every
# trustReloadInterval (10 seconds by default), so a new registration takes up to that long to accept devacct tokens.
set -euo pipefail

addr="${1:-https://localhost:18443}"
dir="${CLUSTER_CERTS_DIR:-hack/cluster/.certs}"

# Must match hack/devoidc's issuer URL and audience.
issuer="https://devoidc.tmprl-system.svc:8444/devacct"
audience="tmprl-connector"

if [[ ! -f $dir/root.pem ]]; then
  echo "error: no cluster certs in $dir; run \`dev up\` (and \`dev tilt\` for the services) first" >&2
  exit 1
fi

# call <token> <service/method> <request JSON>
call() {
  buf curl --protocol grpc --cacert "$dir/root.pem" -H "Authorization: Bearer $1" --reflect-header '*' \
    -d "$3" "$addr/$2"
}

# A devacct token only authenticates once the issuer is registered, and then the providers it lists carry the
# account's ID.
owner="$(scripts/dev-token.sh --issuer devacct --sub dev-owner --groups tmprl-owners)"
if resp="$(call "$owner" identity.v1.IdentityService/ListProviders '{}' 2>/dev/null)"; then
  id="$(jq -r '.providers[0].accountId // empty' <<<"$resp")"
  if [[ -n $id ]]; then
    echo "already seeded: the dev account is $id"
    exit 0
  fi
fi

admin="$(scripts/dev-token.sh --issuer platform)"
id="$(call "$admin" accounts.v1.AccountsService/Create '{"name": "Dev account"}' | jq -r '.account.id')"

req="$(jq -n --arg id "$id" --arg issuer "$issuer" --arg aud "$audience" '{
  accountId: $id,
  spec: {
    issuer: $issuer,
    audience: $aud,
    roleClaims: [{name: "groups", value: "tmprl-owners", role: "ROLE_ADMIN"}]
  }
}')"
if ! out="$(call "$admin" identityadmin.v1.IdentityAdminService/CreateProvider "$req" 2>&1)"; then
  if grep -qi 'already.exists' <<<"$out"; then
    # An earlier run registered the issuer, but the control plane hasn't reloaded it yet. Don't leave the account
    # this run just created behind as a second dev account.
    call "$admin" accounts.v1.AccountsService/Delete "$(jq -n --arg id "$id" '{id: $id}')" >/dev/null
    echo "already seeded: the devacct issuer is registered, but the control plane hasn't loaded it yet." \
      "Re-run \`dev seed\` in a few seconds to print the dev account's ID."
    exit 0
  fi

  echo "registering the devacct issuer for account $id failed:" >&2
  echo "$out" >&2
  exit 1
fi

echo "seeded: the dev account is $id. devacct tokens reach it within trustReloadInterval (10 seconds by default)."
