#!/usr/bin/env bash
# Generates a throwaway PKI for running the API servers locally, mirroring the production layout:
#
#   root.pem / root-key.pem        root CA; the data plane trusts it for client certs (--tls-client-ca-file)
#   server.pem / server-key.pem    server cert for localhost and 127.0.0.1, issued by the root (both planes use it)
#   issuing-ca.pem / issuing-ca-key.pem
#                                  issuing CA for client certs, issued by the root. It carries no identity.
#   client.pem / client-key.pem    client leaf for the "dev-client" service account in "devacct"
#                                  (tmprl://accounts/devacct and tmprl://service-accounts/dev-client), issued by the
#                                  issuing CA, used by `dev curl`. client.pem holds the leaf followed by
#                                  issuing-ca.pem, so clients send the chain the server needs.
#   oidc-key.pem                   ES256 signing key for the dev OIDC issuers (`dev oidc`, hack/devoidc)
#   issuers.yaml                   OIDC issuers file (--oidc-issuers-file) registering the dev issuers: a platform
#                                  issuer for global admins and one for "devacct"
#   denied.txt                     empty denylist (--denylist-file); add `account devacct`,
#                                  `service-account devacct/dev-client`, or a cert fingerprint to try revocation
#
# Everything goes in hack/.certs/ (gitignored), replacing whatever was there. Never use these outside local dev.
set -euo pipefail

dir="${1:-hack/.certs}"
account_id="devacct"
service_account="dev-client"
days=365

rm -rf "$dir"
mkdir -p "$dir"
cd "$dir"

# newcert NAME SUBJECT EXTENSIONS [SIGNER]
# Creates NAME-key.pem and NAME.pem. Without SIGNER the cert is self-signed (a root).
newcert() {
  local name=$1 subject=$2 extensions=$3 signer=${4:-}

  openssl ecparam -name prime256v1 -genkey -noout -out "$name-key.pem"
  openssl req -new -key "$name-key.pem" -subj "$subject" -out "$name.csr"
  printf '%b\n' "$extensions" >"$name.ext"

  if [[ -z $signer ]]; then
    openssl x509 -req -in "$name.csr" -signkey "$name-key.pem" -extfile "$name.ext" -days "$days" -out "$name.pem"
  else
    openssl x509 -req -in "$name.csr" -CA "$signer.pem" -CAkey "$signer-key.pem" -CAcreateserial \
      -extfile "$name.ext" -days "$days" -out "$name.pem"
  fi

  rm "$name.csr" "$name.ext"
}

newcert root "/CN=tmprl-connector dev root CA" \
  'basicConstraints=critical,CA:TRUE\nkeyUsage=critical,keyCertSign,cRLSign'

newcert server "/CN=localhost" \
  'subjectAltName=DNS:localhost,IP:127.0.0.1\nkeyUsage=critical,digitalSignature\nextendedKeyUsage=serverAuth' root

newcert issuing-ca "/CN=tmprl-connector dev issuing CA" \
  'basicConstraints=critical,CA:TRUE,pathlen:0\nkeyUsage=critical,keyCertSign\nextendedKeyUsage=clientAuth' root

newcert client "/CN=$service_account" \
  "keyUsage=critical,digitalSignature\nextendedKeyUsage=clientAuth\nsubjectAltName=URI:tmprl://accounts/$account_id,URI:tmprl://service-accounts/$service_account" issuing-ca

# Clients must send the issuing CA along with their leaf.
cat issuing-ca.pem >>client.pem

openssl ecparam -name prime256v1 -genkey -noout -out oidc-key.pem

# The issuer URLs and audience must match hack/devoidc.
cat >issuers.yaml <<EOF
platform:
  issuer: https://localhost:8444/platform
  audience: tmprl-connector
  requiredClaim: {name: groups, value: tmprl-platform-admins}
accounts:
  - issuer: https://localhost:8444/$account_id
    account: $account_id
    audience: tmprl-connector
    accountAdminClaim: {name: groups, value: tmprl-owners}
EOF

: >denied.txt
rm -f ./*.srl
chmod 600 ./*-key.pem

echo "dev certificates and OIDC issuers for account \"$account_id\" written to $dir/"
