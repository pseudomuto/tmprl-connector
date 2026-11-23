#!/usr/bin/env bash
# Generates a throwaway PKI for running the control plane server locally, mirroring the production layout:
#
#   root.pem / root-key.pem        root CA; the server trusts it for client certs (--tls-client-ca-file)
#   server.pem / server-key.pem    server cert for localhost and 127.0.0.1, issued by the root
#   account.pem / account-key.pem  account intermediate for "devacct" (tmprl://accounts/devacct), issued by the
#                                  root
#   client.pem / client-key.pem    client leaf issued by the account intermediate, used by `dev curl`. client.pem holds
#                                  the leaf followed by account.pem, so clients send the chain the server needs.
#   admin.pem / admin-key.pem      admin intermediate for "devadmin" (tmprl://accounts/devadmin plus
#                                  tmprl://roles/admin), issued by the root
#   admin-client.pem / admin-client-key.pem
#                                  client leaf issued by the admin intermediate, used by `dev curl-admin`. Like
#                                  client.pem, it holds the leaf followed by admin.pem.
#   denied.txt                     empty intermediate denylist (--denied-intermediates-file); add
#                                  `openssl x509 -in account.pem -noout -fingerprint -sha256` output to try revocation
#
# Everything goes in .certs/ (gitignored), replacing whatever was there. Never use these outside local dev.
set -euo pipefail

dir="${1:-.certs}"
account_id="devacct"
admin_account_id="devadmin"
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

newcert account "/CN=$account_id intermediate" \
  "basicConstraints=critical,CA:TRUE,pathlen:0\nkeyUsage=critical,keyCertSign\nextendedKeyUsage=clientAuth\nsubjectAltName=URI:tmprl://accounts/$account_id" root

newcert client "/CN=$account_id dev client" \
  'keyUsage=critical,digitalSignature\nextendedKeyUsage=clientAuth' account

newcert admin "/CN=$admin_account_id intermediate" \
  "basicConstraints=critical,CA:TRUE,pathlen:0\nkeyUsage=critical,keyCertSign\nextendedKeyUsage=clientAuth\nsubjectAltName=URI:tmprl://accounts/$admin_account_id,URI:tmprl://roles/admin" root

newcert admin-client "/CN=$admin_account_id dev client" \
  'keyUsage=critical,digitalSignature\nextendedKeyUsage=clientAuth' admin

# Clients must send the intermediate along with their leaf.
cat account.pem >>client.pem
cat admin.pem >>admin-client.pem

: >denied.txt
rm -f ./*.srl
chmod 600 ./*-key.pem

echo "dev certificates for account \"$account_id\" and admin account \"$admin_account_id\" written to $dir/"
