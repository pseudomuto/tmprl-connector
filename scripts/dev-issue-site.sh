#!/usr/bin/env bash
# Creates a site in the dev account and issues its certificate through the control plane's sites.v1.SitesService in
# the kind cluster, the way an account admin would. Needs `dev up`, `dev tilt`, and `dev seed`. The certificate
# authenticates to the data plane (https://localhost:19443).
#
#   scripts/dev-issue-site.sh <site-id> [--secret] [addr]
#
# With --secret, it also writes the certificate to a kubernetes.io/tls Secret named <site-id>-tls in the cluster's
# tmprl-system namespace, replacing any that exists, which is where a Site with that name looks for it (see
# operator/config/samples/site.yaml). An existing site is reused. Writes <site-id>.pem (the leaf followed by the issuing CA, ready to present as a client
# cert) and <site-id>-key.pem to $CLUSTER_CERTS_DIR (default hack/cluster/.certs). The private key never leaves this
# machine: only a CSR is sent. Never use these outside local dev.
set -euo pipefail

usage="usage: scripts/dev-issue-site.sh <site-id> [--secret] [addr]"
site="${1:?$usage}"
shift
secret=false
addr="https://localhost:18443"
for arg in "$@"; do
  case "$arg" in
    --secret) secret=true ;;
    -*)
      echo "error: unknown flag $arg; $usage" >&2
      exit 1
      ;;
    *) addr="$arg" ;;
  esac
done
dir="${CLUSTER_CERTS_DIR:-hack/cluster/.certs}"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

# An account admin token for the dev account, which `dev seed` creates and records in devacct.env. The control
# plane takes the account from the token's client, never the request.
if [[ ! -f $dir/devacct.env ]]; then
  echo "error: no dev account in $dir/devacct.env; run \`dev seed\` first" >&2
  exit 1
fi
# shellcheck source=/dev/null
source "$dir/devacct.env"
account="${DEVACCT_ID:?DEVACCT_ID missing from $dir/devacct.env; run \`dev seed\` again}"
token="$(scripts/dev-token.sh --account devacct --user owner)"

call() {
  buf curl --protocol grpc --cacert "$dir/root.pem" \
    -H "Authorization: Bearer $token" --reflect-header '*' \
    -d @"$1" "$addr/sites.v1.SitesService/$2"
}

# Create the site, reusing it if it already exists.
jq -n --arg id "$site" '{id: $id}' >"$tmp/create.json"
if ! call "$tmp/create.json" CreateSite >"$tmp/create-resp.json" 2>"$tmp/create-err.txt"; then
  if ! grep -q already_exists "$tmp/create-resp.json" "$tmp/create-err.txt"; then
    echo "creating site $account/$site failed:" >&2
    cat "$tmp/create-resp.json" "$tmp/create-err.txt" >&2
    exit 1
  fi
fi

openssl ecparam -name prime256v1 -genkey -noout -out "$tmp/key.pem"
openssl req -new -key "$tmp/key.pem" -subj "/CN=$site" -out "$tmp/csr.pem"

# Proto JSON encodes bytes fields as base64.
jq -n --arg id "$site" --arg csr "$(base64 <"$tmp/csr.pem" | tr -d '\n')" '{siteId: $id, csr: $csr}' >"$tmp/req.json"
call "$tmp/req.json" IssueCertificate >"$tmp/resp.json"

jq -r '.certificate.chain' "$tmp/resp.json" | base64 -d >"$tmp/chain.pem"
grep -q "BEGIN CERTIFICATE" "$tmp/chain.pem" || {
  echo "unexpected response:" >&2
  cat "$tmp/resp.json" >&2
  exit 1
}

install -m 600 "$tmp/key.pem" "$dir/$site-key.pem"
install -m 644 "$tmp/chain.pem" "$dir/$site.pem"
echo "issued $account/$site (expires $(jq -r '.certificate.notAfter' "$tmp/resp.json")): $dir/$site.pem, $dir/$site-key.pem"

if $secret; then
  kube=(kubectl --context kind-tmprl-connector -n tmprl-system)
  "${kube[@]}" create secret tls "$site-tls" --cert="$dir/$site.pem" --key="$dir/$site-key.pem" \
    --dry-run=client -o yaml | "${kube[@]}" apply -f - >/dev/null
  echo "wrote Secret tmprl-system/$site-tls"
fi
