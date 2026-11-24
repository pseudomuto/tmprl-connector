#!/usr/bin/env bash
# Prints a bearer token from the kind cluster's dev OIDC issuers (hack/devoidc), backing `dev token` and the helpers
# that call the control plane. It runs `devoidc mint` inside the devoidc pod, so the signing key never leaves the
# cluster. Needs `dev up` and `dev tilt`.
#
#   scripts/dev-token.sh --issuer platform                                a global admin
#   scripts/dev-token.sh --issuer devacct --sub owner --groups tmprl-owners   a devacct account admin
#
# Every other flag is passed to `devoidc mint`. Never use these tokens outside local dev.
set -euo pipefail

exec kubectl --context kind-tmprl-connector -n tmprl-system exec deploy/devoidc -- /devoidc mint "$@"
