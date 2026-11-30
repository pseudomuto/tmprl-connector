# Deploying the operator and registering a site

**Who:** an account admin at the customer (a user whose token carries the admin role claim on their account's
identity provider).
**Result:** a site certificate that authenticates to the data plane, and the operator running in the
customer's cluster with a `Site` for it.

> [!IMPORTANT]
> **Partly implemented.** You can do every step below today, but the pieces aren't connected yet:
>
> - The operator doesn't talk to the data plane. Its chart has no setting for the data plane URL or the certificate,
>   and its `Site` reconciler only marks the resource Ready.
> - `status.v1.StatusService/Heartbeat` only logs the heartbeat on the data plane.
> - Nothing renews the certificate automatically.
>
> Steps marked **(not implemented yet)** describe the intended flow, so this playbook can be filled in as it lands.

## Before you start

From your platform admin (see [adding a new customer](../admin/adding-a-customer.md)):

- your account ID, e.g. `k3x9q`, and your Dex client ID, `acct-k3x9q`;
- the control plane URL (`$CP`), the data plane URL (`$DP`), and the Dex broker's issuer URL;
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

An empty response (`{}`) means the data plane verified the chain and took your account from it. `Unauthenticated`
means the chain didn't verify, e.g. `site.pem` is missing the issuing CA, or the certificate expired.

## 3. Store the certificate in the cluster

```sh
kubectl create namespace tmprl-system
kubectl -n tmprl-system create secret tls tmprl-connector-site --cert=site.pem --key=site-key.pem
```

Delete `site-key.pem` from your machine once it's in the Secret.

> [!NOTE]
> **(Not implemented yet)** The operator will read this Secret to call the data plane, and renew the certificate
> through `certificates.v1.CertificatesService/Renew` before `notAfter`. Until then, the certificate lives for the
> platform's configured lifetime (24 hours by default) and isn't renewed.

## 4. Install the operator

```sh
helm install tmprl-connector charts/tmprl-connector -n tmprl-system
```

The chart installs the `Site` custom resource definition (`sites.tmprl.pseudomuto.com`) and the operator Deployment.
`values.yaml` covers the image, replicas, and resources.

Check it's running:

```sh
kubectl -n tmprl-system rollout status deployment/tmprl-connector
```

## 5. Create the site

`Site` is cluster-scoped. Its name is the site's ID, so it follows the same rules as `Register`'s `id`: lowercase
letters, digits, `-`, and `.`.

```yaml
apiVersion: tmprl.pseudomuto.com/v1alpha1
kind: Site
metadata:
  name: my-site
spec:
  accountId: k3x9q
  description: Production cluster in us-east-1
```

```sh
kubectl apply -f site.yaml
kubectl get site my-site -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}'
```

`True` means the operator reconciled it.

> [!NOTE]
> **(Not implemented yet)** The operator will heartbeat to the data plane for each `Site` using the certificate from
> step 3, and `Ready` will reflect whether heartbeats succeed. Today it only means the operator saw the resource.

## Revoking access

- **Lost or leaked key:** ask your platform admin to deny the whole site (`site k3x9q/my-site`). Denying only the
  certificate's fingerprint isn't enough, since a holder of the key could renew it. Then issue a certificate for a new
  site ID; the denied ID stays denied.
- **Removing the site:** ask your platform admin to deny the site (`site k3x9q/my-site`), then delete the `Site`
  resource and delete the site from your account with `sites.v1.SitesService/DeleteSite`. Deleting alone revokes
  nothing: the data plane can't see that the site is gone, so whoever holds its key can keep renewing the certificate
  indefinitely until the site is denied. **(Not implemented yet)** deleting the `Site` will also stop its heartbeats.
