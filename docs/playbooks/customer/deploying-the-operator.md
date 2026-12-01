# Deploying the operator and registering a site

**Who:** an account admin at the customer (a user whose token carries the admin role claim on their account's
identity provider).
**Result:** a site in your account, its certificate in your cluster, and the operator sending heartbeats to the data
plane for it and renewing the certificate before it expires.

## Before you start

From your platform admin (see [adding a new customer](../admin/adding-a-customer.md)):

- your account ID, e.g. `k3x9q`, and your Dex client ID, `acct-k3x9q`;
- the control plane URL (`$CP`), the data plane URL (`$DP`, e.g. `https://dp.example.com:443`), and the Dex broker's
  issuer URL;
- the CA certificate the data plane's serving certificate chains to, if it isn't publicly trusted (`ca.pem` below).

You also need:

- an account admin token (`$TOKEN`). It comes from the Dex broker, not straight from your identity provider: sign in
  through Dex as your client, `acct-k3x9q`, requesting the scopes `openid federated:id groups email`. The control plane
  rejects a token requested without `federated:id`, and `groups` and `email` carry the claims your role claims match.
  See [Conventions](../README.md#conventions) for ways to get one;
- `kubectl` and `helm` access to the cluster the operator runs in;
- `openssl`, `jq`, and [`buf`](https://buf.build/docs/installation/).

## 1. Create the site and issue its certificate

The certificate is your site's identity on the data plane, and the operator in the site's cluster presents it. The
site's ID is a DNS label (lowercase letters, digits, and hyphens, at most 63 characters), e.g. `my-site`. Use the same
ID for the `Site` you create in step 5.

Create the site in your account first. The control plane only issues certificates for sites that exist:

```sh
buf curl --protocol grpc -H "Authorization: Bearer $TOKEN" --reflect-header '*' \
  -d '{"id": "my-site", "description": "Production cluster in us-east-1"}' \
  "$CP/sites.v1.SitesService/CreateSite"
```

`AlreadyExists` means your account already has a site with that ID. List them with
`sites.v1.SitesService/ListSites`.

Generate the key on your own machine. Only a certificate signing request (CSR) leaves it:

```sh
openssl ecparam -name prime256v1 -genkey -noout -out site-key.pem
openssl req -new -key site-key.pem -subj "/CN=my-site" -out site.csr
```

Ask the control plane to sign it. Proto JSON encodes the CSR (a bytes field) as base64:

```sh
jq -n --arg csr "$(base64 <site.csr | tr -d '\n')" '{siteId: "my-site", csr: $csr}' >req.json

buf curl --protocol grpc -H "Authorization: Bearer $TOKEN" --reflect-header '*' \
  -d @req.json "$CP/sites.v1.SitesService/IssueCertificate" >resp.json

jq -r '.certificate.chain' resp.json | base64 -d >site.pem
jq -r '.certificate.notAfter' resp.json
```

`site.pem` holds the leaf followed by the issuing CA: present the whole file as the client certificate. The server sets
the certificate's identity itself, from your token's account and the `siteId` you passed; anything else in the CSR is
ignored.

Errors:

- `PermissionDenied`: your token isn't an account admin's, or the site or account is on the platform's
  denylist (the message says which).
- `NotFound`: your account has no site with that ID; create it first.
- `InvalidArgument`: the CSR isn't a valid PEM-encoded request, or its key is too weak (use ECDSA P-256 or stronger,
  or RSA 2048 or stronger).

## 2. Check the certificate against the data plane

Send a heartbeat by hand, the same call the operator makes, to check that the data plane accepts the certificate:

```sh
buf curl --protocol grpc --cacert ca.pem --cert site.pem --key site-key.pem \
  -d '{}' "$DP/status.v1.StatusService/Heartbeat"
```

An empty response (`{}`) means the data plane verified the chain and took your account from it. The data plane checks
the certificate during the TLS handshake, so a rejected one fails as `Unavailable` with a TLS error rather than at the
RPC: for example, `site.pem` is missing the issuing CA, the certificate expired, or the site is denied.

## 3. Store the certificate in the cluster

Give the operator a namespace of its own. It reads and caches every Secret in its namespace, so don't share one with
other workloads' secrets:

```sh
kubectl create namespace tmprl-connector
kubectl -n tmprl-connector create secret tls my-site-tls --cert=site.pem --key=site-key.pem
```

`site.pem` must stay as the control plane returned it, the leaf followed by the issuing CA. Delete `site-key.pem` from
your machine once it's in the Secret.

The operator renews the certificate in this Secret before it expires, so don't manage the Secret with a tool that
would put the old certificate back (a GitOps sync or External Secrets, for example).

To replace the certificate later, for example after issuing a new one, update the Secret in place:

```sh
kubectl -n tmprl-connector create secret tls my-site-tls --cert=site.pem --key=site-key.pem \
  --dry-run=client -o yaml | kubectl apply -f -
```

## 4. Install the operator

The chart needs the data plane's address as `host:port`. If the data plane's serving certificate isn't publicly
trusted, put its CA (`ca.pem`) in a Secret and point the chart at it; only that key is mounted into the operator:

```sh
kubectl -n tmprl-connector create secret generic dataplane-ca --from-file=ca.crt=ca.pem

helm install tmprl-connector charts/tmprl-connector -n tmprl-connector \
  --set dataplane.address=dp.example.com:443 \
  --set dataplane.ca.secretName=dataplane-ca \
  --set dataplane.ca.key=ca.crt
```

Leave out the `dataplane.ca` settings for a publicly trusted data plane. The chart installs the `Site` custom resource
definition (`sites.tmprl.pseudomuto.com`), the operator Deployment, and a Role that lets it read and update Secrets in
its own namespace only. `values.yaml` covers the image, replicas, and resources.

Check it's running:

```sh
kubectl -n tmprl-connector rollout status deployment/tmprl-connector
```

## 5. Create the Site

`Site` is cluster-scoped. Its name is the site's ID from step 1, and `credentialsSecretName` names the Secret from step
3 in the operator's namespace:

```yaml
apiVersion: tmprl.pseudomuto.com/v1alpha1
kind: Site
metadata:
  name: my-site
spec:
  description: Production cluster in us-east-1
  credentialsSecretName: my-site-tls
  # How often to send a heartbeat. Defaults to 30s; at least 5s.
  heartbeatInterval: 30s
```

```sh
kubectl apply -f site.yaml
kubectl get site my-site
```

Within a heartbeat interval, `ACCOUNT` shows your account ID and `READY` is `True`: the data plane accepted the
operator's heartbeat. From then on the operator sends one every interval and renews the certificate once two thirds of
its lifetime have passed, writing the new one back to the Secret.

## Troubleshooting

`kubectl describe site my-site` shows three conditions: `Heartbeating`, `CertificateRenewed` (once a renewal has been
attempted), and `Ready`, which is `False` with the reason below when anything is wrong. The operator's logs
(`kubectl -n tmprl-connector logs deployment/tmprl-connector`) have the details.

| `Ready` reason | What it means | What to do |
| --- | --- | --- |
| `CredentialsInvalid` | The Secret is missing, or doesn't hold a usable certificate and key: no `tls.key`, a key that doesn't match, a chain that isn't the leaf then the issuing CA, or an expired certificate. The message says which. | Fix or replace the Secret (step 3). For an expired certificate, issue a new one (step 1). The operator picks up the change at once. |
| `SiteMismatch` | The certificate is for a different site than the `Site`'s name. | Issue a certificate for this site's ID, or point `credentialsSecretName` at the right Secret. |
| `HeartbeatFailed` | The data plane refused or didn't answer the heartbeat. The message has the gRPC code: `Unavailable` usually means it can't be reached or rejected the certificate at the handshake (for example, the site is denied). | Check `dataplane.address` and `dataplane.ca`, and that the manual check in step 2 still works. |
| `RenewalFailed` | Renewing the certificate failed, or the operator couldn't write the renewed one to the Secret. Heartbeats continue with the current certificate until it expires. | Fix the cause in the message. If the certificate is close to expiring, issue a new one (step 1) and replace the Secret (step 3). |

## Revoking access

- **Lost or leaked key:** ask your platform admin to deny the whole site (`site k3x9q/my-site`). Denying only the
  certificate's fingerprint isn't enough, since a holder of the key could renew it. Then create a site with a new ID
  and issue its certificate (step 1); the denied ID stays denied.
- **Removing the site:** ask your platform admin to deny the site (`site k3x9q/my-site`), then delete the `Site`
  resource, which stops its heartbeats, and delete the site from your account with
  `sites.v1.SitesService/DeleteSite`. Deleting alone revokes nothing: the data plane can't see that the site is gone, so
  whoever holds its key can keep renewing the certificate indefinitely until the site is denied.
