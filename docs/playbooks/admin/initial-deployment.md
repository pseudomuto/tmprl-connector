# Initial deployment

**Who:** a platform operator with access to the target Kubernetes cluster.
**Result:** a running control plane and data plane, with the platform account bootstrapped so global admins can sign
in.

Both planes ship in one Helm chart, `charts/tmprl-connector-api`. Enable both in one release, or install the chart once
per plane (each with only that plane enabled) to run them in different clusters or namespaces. The chart never handles
key material: every certificate, key, and connection string comes from a Secret you create.

## Before you start

You need:

1. **A Postgres database** for the control plane, and its connection URL, e.g.
   `postgres://tmprl:...@db.example.com:5432/tmprl?sslmode=verify-full`.
2. **A PKI** with this shape, since client chains must be exactly leaf -> issuing CA -> root:
   - a root CA;
   - an issuing CA signed by the root, which signs service account certificates. Both planes hold its key;
   - a serving certificate for each plane's hostname.
3. **The platform identity provider**: an OIDC issuer your operators sign in with, an OAuth client (its client ID is
   the audience), and a claim that marks global admins, e.g. `groups` containing `tmprl-platform-admins`. Its issuer
   must resolve to a public address unless you list its host in `controlplane.oidc.allowedPrivateHosts`.

## 1. Create the secrets

In the release's namespace:

| Secret | Keys | Chart value |
| --- | --- | --- |
| Control plane serving certificate | `tls.crt`, `tls.key` | `controlplane.tls.secretName` |
| Data plane serving certificate | `tls.crt`, `tls.key` | `dataplane.tls.secretName` |
| Issuing CA | `tls.crt`, `tls.key` | `issuingCA.secretName` |
| Root CA bundle clients must chain to | any, e.g. `tls.crt` or `ca.crt` | `dataplane.clientCA.secretName` and `.key` |
| Database URL | `url` | `controlplane.database.secretName` (and `.key`) |
| Extra CAs for the identity provider (optional) | `ca.crt` | `controlplane.oidc.ca.secretName` |

cert-manager or external-secrets can create all of these.

> [!TIP]
> **With cert-manager**, these resources create the PKI and both serving certificates in the release's namespace. They
> follow the same layout as the dev cluster (`hack/cluster/infra/pki.yaml`). Replace the `dnsNames` with the hostnames
> clients use.
>
> ```yaml
> apiVersion: cert-manager.io/v1
> kind: Issuer
> metadata:
>   name: tmprl-selfsigned
> spec:
>   selfSigned: {}
> ---
> apiVersion: cert-manager.io/v1
> kind: Certificate
> metadata:
>   name: tmprl-root
> spec:
>   isCA: true
>   commonName: tmprl-connector root CA
>   secretName: tmprl-root-ca
>   duration: 87600h # 10 years; see "Certificate rotation" below
>   privateKey:
>     algorithm: ECDSA
>     size: 256
>   issuerRef:
>     kind: Issuer
>     name: tmprl-selfsigned
> ---
> apiVersion: cert-manager.io/v1
> kind: Issuer
> metadata:
>   name: tmprl-root
> spec:
>   ca:
>     secretName: tmprl-root-ca
> ---
> # Signs service account certificates through the API servers. It must
> # carry no tmprl:// URI SANs: the data plane rejects any intermediate that
> # does.
> apiVersion: cert-manager.io/v1
> kind: Certificate
> metadata:
>   name: tmprl-issuing-ca
> spec:
>   isCA: true
>   commonName: tmprl-connector issuing CA
>   secretName: tmprl-issuing-ca
>   duration: 8760h
>   privateKey:
>     algorithm: ECDSA
>     size: 256
>   usages:
>     - cert sign
>     - client auth
>   issuerRef:
>     kind: Issuer
>     name: tmprl-root
> ---
> apiVersion: cert-manager.io/v1
> kind: Certificate
> metadata:
>   name: tmprl-controlplane
> spec:
>   secretName: tmprl-controlplane-tls
>   dnsNames:
>     - cp.example.com
>   privateKey:
>     algorithm: ECDSA
>     size: 256
>   usages:
>     - digital signature
>     - server auth
>   issuerRef:
>     kind: Issuer
>     name: tmprl-root
> ---
> apiVersion: cert-manager.io/v1
> kind: Certificate
> metadata:
>   name: tmprl-dataplane
> spec:
>   secretName: tmprl-dataplane-tls
>   dnsNames:
>     - dp.example.com
>   privateKey:
>     algorithm: ECDSA
>     size: 256
>   usages:
>     - digital signature
>     - server auth
>   issuerRef:
>     kind: Issuer
>     name: tmprl-root
> ```
>
> Then point the chart at the Secrets cert-manager writes:
>
> | Chart value | Secret | Key |
> | --- | --- | --- |
> | `issuingCA.secretName` | `tmprl-issuing-ca` | `tls.crt`, `tls.key` |
> | `dataplane.clientCA` | `tmprl-root-ca` | `tls.crt` (the root itself) |
> | `controlplane.tls.secretName` | `tmprl-controlplane-tls` | |
> | `dataplane.tls.secretName` | `tmprl-dataplane-tls` | |
>
> `tmprl-issuing-ca`'s `ca.crt` also holds the root, so `secretName: tmprl-issuing-ca` with `key: ca.crt` works for
> `dataplane.clientCA` too.
>
> The serving certificates don't have to come from this root: any issuer clients trust works, including a public ACME
> one. Only client chains have to end at `tmprl-root`.

> [!WARNING]
> **Don't create a cert-manager `Issuer` from `tmprl-issuing-ca` outside local dev.** It would let anyone who can
> create a `Certificate` in the namespace mint a service account certificate for any account. Service account
> certificates come only from the API (`IssueCertificate`, then `Renew`), which sets the identity itself and checks the
> denylist. And never issue client certificates straight from `tmprl-root`: the data plane rejects leaves signed by the
> root.
>
> The root's key sits in the cluster with this setup. For production, consider keeping the root offline: sign the
> issuing CA elsewhere, then load it into `tmprl-issuing-ca` with external-secrets and give the data plane only the
> root's certificate.

## 2. Write the values

```yaml
issuingCA:
  secretName: tmprl-issuing-ca
  certLifetime: 24h

dataplane:
  enabled: true
  tls:
    secretName: tmprl-dataplane-tls
  clientCA:
    secretName: tmprl-root-ca
    key: tls.crt # the root's own Secret; use ca.crt for a CA chain Secret
  # Optional: accept signed service account assertions, for clients behind a
  # TLS-terminating proxy. Use a value unique to this data plane.
  # assertionAudience: https://dp.example.com

controlplane:
  enabled: true
  tls:
    secretName: tmprl-controlplane-tls
  database:
    secretName: tmprl-database
    key: url
  bootstrap:
    platform:
      issuer: https://ops-idp.example.com
      audience: tmprl-connector
      adminClaims:
        - groups=tmprl-platform-admins
  oidc:
    # Issuers several customers may register themselves, each with its own
    # client ID. Leave empty to have global admins add second and later
    # accounts on a shared issuer.
    sharedIssuers:
      - https://accounts.google.com
```

`values.yaml` documents every other setting (replicas, Service types, `trustReloadInterval`, the denylist).

## 3. Install

```sh
helm install tmprl charts/tmprl-connector-api -n tmprl-system -f values.yaml
```

Before the Deployments change, Helm runs two Jobs in order:

1. `controlplane-migrate` (`controlplane migrate up`) applies the database migrations.
2. `controlplane-bootstrap` (`controlplane bootstrap`) creates the `platform` account and registers the platform
   identity provider from `controlplane.bootstrap.platform`.

The control plane refuses to start until both have run.

## 4. Check it worked

1. Both Jobs completed: `kubectl -n tmprl-system get jobs`. A failed Job's logs say why, e.g. an unreachable database
   or an invalid issuer.
2. Both servers are ready. Their health ports serve `/readyz` (8081 for the control plane, 9081 for the data plane);
   the Pods' readiness probes use them.
3. A global admin can call the control plane. Sign in to the platform identity provider as someone with the admin
   claim, then list the platform account's providers:

   ```sh
   buf curl --protocol grpc -H "Authorization: Bearer $TOKEN" --reflect-header '*' \
     -d '{"accountId": "platform"}' \
     "$CP/identityadmin.v1.IdentityAdminService/ListProviders"
   ```

   The response lists the bootstrapped provider. `Unauthenticated` means the token's `iss` or `aud` doesn't match the
   bootstrap values, or it lacks the admin claim.

Next: [adding a new customer](adding-a-customer.md).

## Upgrades

`helm upgrade` reruns both Jobs. The chart owns the bootstrapped provider: each upgrade resets its role claims and
`require_role_claim` to the values above, discarding changes made through the API. Manage any other platform
providers through the API.

Upgrading from a release that used `oidc.issuersFile` (chart: `controlplane.oidc.issuers` or `existingConfigMap`) is a
breaking change. The chart and server refuse the old settings; see "Upgrading to database identity providers" in
`.github/CONTRIBUTING.md`.

## Certificate rotation

The servers pick up renewed Secrets without a restart: the serving certificates and the issuing CA when their files
change, and the client root bundle every `trustReloadInterval`. Kubernetes updates a mounted Secret's files within
about a minute of the Secret changing.

> [!TIP]
> **With cert-manager**, renewals happen on their own. What each one affects:
>
> - **Serving certificates**: nothing for clients, as long as they trust the issuer.
> - **Issuing CA**: certificates it already signed keep working, since they chain to the same root. New ones come from
>   the renewed CA.
> - **Root**: if the renewed root has a new key, every existing client chain stops verifying, because the data plane
>   trusts only the bundle in `dataplane.clientCA`. Give the root a long `duration` and plan its rotation: put the old
>   and new roots in one bundle Secret, re-issue the issuing CA from the new root, let service accounts renew, then
>   drop the old root.

## If global admins are locked out

The API refuses to delete or strip the platform account's last admin-capable provider, so this usually means the
identity provider changed (e.g. a renamed group). Fix `controlplane.bootstrap.platform` and run `helm upgrade`: the
bootstrap Job restores the provider. Without Helm, run
`controlplane bootstrap --platform-issuer ... --platform-audience ... --platform-admin-claim ...` with `$DATABASE_URL`
set.
