#!/usr/bin/env bash
# Issues a certificate for a service account in the dev account through the control plane's
# serviceaccounts.v1.ServiceAccountsService/IssueCertificate API in the kind cluster, the way an account admin would.
# Needs `dev up`, `dev tilt`, and `dev seed`. The certificate authenticates to the data plane (https://localhost:19443).
#
#   scripts/dev-issue-sa.sh <name> [addr]
#
# Writes <name>.pem (the leaf followed by the issuing CA, ready to present as a client cert) and <name>-key.pem to
# $CLUSTER_CERTS_DIR (default hack/cluster/.certs). The private key never leaves this machine: only a CSR is sent.
# Never use these outside local dev.
set -euo pipefail

name="${1:?usage: scripts/dev-issue-sa.sh <name> [addr]}"
addr="${2:-https://localhost:18443}"
dir="${CLUSTER_CERTS_DIR:-hack/cluster/.certs}"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

openssl ecparam -name prime256v1 -genkey -noout -out "$tmp/key.pem"
openssl req -new -key "$tmp/key.pem" -subj "/CN=$name" -out "$tmp/csr.pem"

# An account admin token from devoidc's devacct issuer, which `dev seed` registers for the dev account (see
# hack/devoidc and scripts/dev-seed.sh). The control plane takes the account from that registration.
token="$(scripts/dev-token.sh --issuer devacct --sub dev-owner --groups tmprl-owners)"

# Proto JSON encodes bytes fields as base64.
jq -n --arg name "$name" --arg csr "$(base64 <"$tmp/csr.pem" | tr -d '\n')" '{name: $name, csr: $csr}' >"$tmp/req.json"

buf curl --protocol grpc --cacert "$dir/root.pem" \
  -H "Authorization: Bearer $token" --reflect-header '*' \
  -d @"$tmp/req.json" \
  "$addr/serviceaccounts.v1.ServiceAccountsService/IssueCertificate" >"$tmp/resp.json"

jq -r '.certificate.chain' "$tmp/resp.json" | base64 -d >"$tmp/chain.pem"
grep -q "BEGIN CERTIFICATE" "$tmp/chain.pem" || {
  echo "unexpected response:" >&2
  cat "$tmp/resp.json" >&2
  exit 1
}

# The dev account's ID is assigned by the server; the leaf's account URI SAN says which it is.
account="$(openssl x509 -in "$tmp/chain.pem" -noout -text | grep -o 'tmprl://accounts/[a-z0-9]*' | head -n 1)"
account="${account#tmprl://accounts/}"

install -m 600 "$tmp/key.pem" "$dir/$name-key.pem"
install -m 644 "$tmp/chain.pem" "$dir/$name.pem"
echo "issued $account/$name (expires $(jq -r '.certificate.notAfter' "$tmp/resp.json")): $dir/$name.pem, $dir/$name-key.pem"
