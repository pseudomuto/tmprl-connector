# Initial deployment

**Who:** a platform admin with access to the target Kubernetes cluster. **Result:** a running Dex broker, control plane,
and data plane, with the platform account bootstrapped so global admins can sign in.

Users never sign in to the control plane directly. They sign in through [Dex](https://dexidp.io), a broker that fronts
every account's upstream identity provider, and the control plane trusts only the tokens Dex issues. Dex also stores
those identity providers (as Dex connectors, one Dex client per account), which the control plane manages through Dex's
gRPC API. So Dex is installed first, as its own release from Dex's chart, and then the API servers.

Both API planes ship in one Helm chart, `charts/tmprl-connector-api`. Enable both in one release, or install the chart
once per plane (each with only that plane enabled) to run them in different clusters or namespaces. The chart never
handles key material: every certificate, key, secret, and connection string comes from a Secret you create.

## Before you start

You need:

1. **A Postgres database** for the control plane, and its connection URL, e.g.
   `postgres://tmprl:...@db.example.com:5432/tmprl?sslmode=verify-full`.
2. **A separate Postgres database and role for Dex**, which only Dex uses. Dex creates its own tables.
3. **A PKI** with this shape, since client chains must be exactly leaf -> issuing CA -> root:
   - a root CA;
   - an issuing CA signed by the root, which signs site certificates. Both planes hold its key;
   - a serving certificate for each plane's hostname.
4. **A CA dedicated to Dex's gRPC API**, signing Dex's gRPC serving certificate and the control plane's client
   certificate, and nothing else. Dex checks a client certificate's chain but not its name, so any certificate this CA
   signs can manage every account's identity providers.
5. **The control plane's public auth URL** (e.g. `https://cp.example.com`) and a publicly trusted certificate for it.
   The control plane's auth listener serves it and proxies login to Dex, so Dex has no ingress of its own. Dex's issuer
   is that URL plus `/auth` (e.g. `https://cp.example.com/auth`), which is the `iss` of every token Dex issues, and
   users' browsers and upstream identity providers' redirects reach Dex through it. You also need the host:port `ctl`
   calls the gRPC API at (e.g. `cp.example.com:443`).
6. **The platform's upstream identity provider**: an OIDC issuer your operators sign in with, and an OAuth client there
   for Dex:
   - its redirect URI is Dex's callback, `<auth publicUrl>/auth/callback` (e.g. `https://cp.example.com/auth/callback`);
   - its client ID and client secret;
   - a claim that marks global admins: `groups`, `email`, or `email_verified`, e.g. `groups` containing
     `tmprl-platform-admins`. Those are the only claims Dex passes through.

   Bootstrap has Dex request the scopes `openid profile email groups` from it. Dex's OIDC connector rejects a sign-in
   whose upstream ID token has no `name` claim, which most providers only send for `profile`, so the upstream must allow
   those scopes. Its issuer must resolve to a public address unless you list its host in
   `controlplane.oidc.allowedPrivateHosts`.

7. **A Temporal frontend** both planes can reach (self-hosted or Temporal Cloud), and a namespace in it. The data plane
   sends each site's heartbeats to a workflow there, and the control plane's worker runs those workflows. For TLS, a
   Secret with `ca.crt` (to replace the system roots) and/or `tls.crt` and `tls.key` (mTLS); for Temporal Cloud's API
   keys, a Secret holding the key.

## 1. Deploy Dex

Install Dex from its own chart (`dex/dex`, from [dexidp/helm-charts](https://github.com/dexidp/helm-charts)) as a
separate release, in any namespace or cluster the control plane can reach. Dex gets no ingress: only the control plane
reaches its web port, through its auth listener. [`dex-values.example.yaml`](dex-values.example.yaml) is a starting
point; it's the kind cluster's values without the dev-only parts. What it sets, and why:

- **Dex v2.46.1 or later** (`image.tag`). Earlier versions let token exchange bypass a client's `allowedConnectors`, and
  the control plane refuses to start against them.
- **The issuer** (`config.issuer`), the control plane's `auth.publicUrl` plus `/auth`.
- **Refresh tokens**, which Dex issues for `offline_access` by default. `ctl` logins refresh with them, so don't disable
  them.
- **Postgres storage**, in Dex's own database. All replicas share it, so a connector change reaches every replica.
- **`DEX_API_CONNECTORS_CRUD=true`**, which lets the control plane manage connectors through the gRPC API.
- **The gRPC API over mTLS** (`config.grpc`), requiring a client certificate from the CA dedicated to it.
- **A placeholder `local` connector** (`enablePasswordDB` with no users), because v2.46.1 won't start without a
  connector. It can't sign anyone in. List it in the control plane's `controlplane.dex.ignoredConnectors` (step 3).
- **The chart's own NetworkPolicy off.** It opens every port, gRPC included, to every source, and NetworkPolicies only
  add access, so it would undo the required one below.

Create its Secrets in Dex's namespace:

| Secret           | Keys                 | Used for                                                                                                                                                         |
| ---------------- | -------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `dex-tls`        | `tls.crt`, `tls.key` | The web endpoint, for the host in `controlplane.dex.webUrl`; only the control plane connects, so it needs to trust it (see `controlplane.oidc.ca`), not browsers |
| `dex-api-tls`    | `tls.crt`, `tls.key` | The gRPC API, from the dedicated CA, for the host in `controlplane.dex.grpcAddr`                                                                                 |
| `dex-api-ca-tls` | `tls.crt`            | The dedicated CA's certificate, which API clients must chain to                                                                                                  |
| `dex-database`   | `password`           | Dex's database role                                                                                                                                              |

Then install it. Don't expose it: the control plane reaches its https port (5554) in the cluster, at
`controlplane.dex.webUrl` (e.g. `https://dex.dex.svc:5554/auth`):

```sh
helm install dex dex --repo https://charts.dexidp.io --version 0.26.0 -n dex -f dex-values.yaml
```

### The network policy is required

Apply [`dex-networkpolicy.example.yaml`](dex-networkpolicy.example.yaml) in Dex's namespace, with your namespaces and
release names. It belongs to Dex's deployment, not the API chart, since a policy only applies in its own namespace. It
allows:

- gRPC (5557) only from the control plane's pods and its bootstrap Job's pods;
- https (5554) only from the control plane's pods, which proxy every login through the auth listener;
- telemetry (5558), which kubelet probes, from anywhere;
- nothing on the chart's plain HTTP port, 5556;
- DNS only through cluster DNS;
- egress anywhere except loopback, private, link-local (cloud metadata), CGNAT, unspecified, multicast, and reserved
  ranges, plus NAT64 (`64:ff9b::/96`), 6to4 (`2002::/16`), and `198.18.0.0/15`;
- Dex's database.

Customers choose the issuer URLs Dex fetches. The control plane checks each issuer's host before writing a connector,
but it can't stop DNS rebinding, and Dex also fetches the token, keys, and userinfo endpoints an upstream's discovery
document names, which nothing else checks. The egress rule is the only complete guard, so don't skip it.

> [!WARNING]
>
> - **Never set `HTTPS_PROXY` (or `HTTP_PROXY`) on Dex.** Its HTTP client honors them, which would route upstream
>   fetches around the egress rules.
> - **Never set `DEX_CONTINUE_ON_CONNECTOR_FAILURE=false`.** Then one account's unreachable identity provider stops Dex
>   from starting, for every account.
> - **Anyone with `pods/portforward` in Dex's namespace bypasses the NetworkPolicy**, leaving mTLS as the only control
>   on the gRPC API. Grant it sparingly.

## 2. Create the API servers' secrets

In the API release's namespace:

| Secret                                                                                                               | Keys                            | Chart value                                                            |
| -------------------------------------------------------------------------------------------------------------------- | ------------------------------- | ---------------------------------------------------------------------- |
| Control plane serving certificate                                                                                    | `tls.crt`, `tls.key`            | `controlplane.tls.secretName`                                          |
| Auth listener certificate, publicly trusted for the auth URL (optional; unset means the serving certificate)         | `tls.crt`, `tls.key`            | `controlplane.auth.tls.secretName`                                     |
| Data plane serving certificate                                                                                       | `tls.crt`, `tls.key`            | `dataplane.tls.secretName`                                             |
| Issuing CA                                                                                                           | `tls.crt`, `tls.key`            | `issuingCA.secretName`                                                 |
| Root CA bundle clients must chain to                                                                                 | any, e.g. `tls.crt` or `ca.crt` | `dataplane.clientCA.secretName` and `.key`                             |
| Database URL                                                                                                         | `url`                           | `controlplane.database.secretName` (and `.key`)                        |
| Dex API client certificate, from the dedicated CA; `ca.crt` holds the roots that sign Dex's gRPC serving certificate | `tls.crt`, `tls.key`, `ca.crt`  | `controlplane.dex.apiClient.secretName`                                |
| The platform upstream's OAuth client secret                                                                          | `client-secret`                 | `controlplane.bootstrap.platform.clientSecret.secretName` (and `.key`) |
| Extra CAs for Dex's web endpoint, if its certificate isn't publicly trusted (optional)                               | `ca.crt`                        | `controlplane.oidc.ca.secretName` (and `.key`)                         |

cert-manager or external-secrets can create all of these.

> [!TIP] **With cert-manager**, these resources create the PKI and both serving certificates in the release's namespace.
> They follow the same layout as the dev cluster (`hack/cluster/infra/pki.yaml`). Replace the `dnsNames` with the
> hostnames clients use.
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
> # Signs site certificates through the API servers. It must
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
> | Chart value                   | Secret                   | Key                         |
> | ----------------------------- | ------------------------ | --------------------------- |
> | `issuingCA.secretName`        | `tmprl-issuing-ca`       | `tls.crt`, `tls.key`        |
> | `dataplane.clientCA`          | `tmprl-root-ca`          | `tls.crt` (the root itself) |
> | `controlplane.tls.secretName` | `tmprl-controlplane-tls` |                             |
> | `dataplane.tls.secretName`    | `tmprl-dataplane-tls`    |                             |
>
> `tmprl-issuing-ca`'s `ca.crt` also holds the root, so `secretName: tmprl-issuing-ca` with `key: ca.crt` works for
> `dataplane.clientCA` too.
>
> The serving certificates don't have to come from this root: any issuer clients trust works, including a public ACME
> one. Only client chains have to end at `tmprl-root`.

> [!WARNING] **Don't create a cert-manager `Issuer` from `tmprl-issuing-ca` outside local dev.** It would let anyone who
> can create a `Certificate` in the namespace mint a site certificate for any account. Site certificates come only from
> the API (`IssueCertificate`, then `Renew`), which sets the identity itself and checks the denylist. And never issue
> client certificates straight from `tmprl-root`: the data plane rejects leaves signed by the root.
>
> The root's key sits in the cluster with this setup. For production, consider keeping the root offline: sign the
> issuing CA elsewhere, then load it into `tmprl-issuing-ca` with external-secrets and give the data plane only the
> root's certificate.

> [!TIP] **The Dex API CA with cert-manager** follows the same pattern, from its own self-signed root. These match the
> dev cluster's (`hack/cluster/infra/pki.yaml`). Replace the `dnsNames` with the host in `controlplane.dex.grpcAddr`.
>
> ```yaml
> apiVersion: cert-manager.io/v1
> kind: Certificate
> metadata:
>   name: dex-api-ca
> spec:
>   isCA: true
>   commonName: tmprl-connector Dex API CA
>   secretName: dex-api-ca-tls
>   duration: 87600h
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
>   name: dex-api
> spec:
>   ca:
>     secretName: dex-api-ca-tls
> ---
> apiVersion: cert-manager.io/v1
> kind: Certificate
> metadata:
>   name: dex-api
> spec:
>   secretName: dex-api-tls
>   dnsNames:
>     - dex.dex.svc
>   privateKey:
>     algorithm: ECDSA
>     size: 256
>   usages:
>     - digital signature
>     - server auth
>   issuerRef:
>     kind: Issuer
>     name: dex-api
> ---
> apiVersion: cert-manager.io/v1
> kind: Certificate
> metadata:
>   name: dex-api-client
> spec:
>   commonName: tmprl-connector-api-controlplane
>   secretName: dex-api-client-tls
>   privateKey:
>     algorithm: ECDSA
>     size: 256
>   usages:
>     - digital signature
>     - client auth
>   issuerRef:
>     kind: Issuer
>     name: dex-api
> ```
>
> `dex-api-client-tls`'s `ca.crt` is the Dex API CA, which also signs Dex's gRPC serving certificate, so it works as
> `controlplane.dex.apiClient.secretName` as is. An `Issuer` only signs `Certificate`s in its own namespace, so when Dex
> runs in another namespace, `dex-api` and `dex-api-tls` belong there and the client certificate here; use a
> `ClusterIssuer` for `dex-api` in that case. Never sign anything else with this CA.

## 3. Write the values

```yaml
issuingCA:
  secretName: tmprl-issuing-ca
  certLifetime: 24h

temporal:
  hostPort: temporal-frontend.temporal.svc:7233
  namespace: tmprl
  # Optional: TLS, with a CA and/or a client certificate from a Secret.
  # tls:
  #   enabled: true
  #   secretName: tmprl-temporal-tls
  #   caCert: true     # the Secret has ca.crt
  #   clientCert: true # the Secret has tls.crt and tls.key (mTLS)
  # Optional: a Temporal Cloud API key (needs tls.enabled, not clientCert).
  # apiKey:
  #   secretName: tmprl-temporal-api-key
  #   key: api-key

dataplane:
  enabled: true
  tls:
    secretName: tmprl-dataplane-tls
  clientCA:
    secretName: tmprl-root-ca
    key: tls.crt # the root's own Secret; use ca.crt for a CA chain Secret
  # Optional: accept signed site assertions, for clients behind a
  # TLS-terminating proxy. Use a value unique to this data plane.
  # assertionAudience: https://dp.example.com

controlplane:
  enabled: true
  tls:
    secretName: tmprl-controlplane-tls
  database:
    secretName: tmprl-database
    key: url
  # The auth listener, which proxies login to Dex. Its certificate replaces
  # the one Dex used to need for the public issuer: browsers and ctl trust
  # the auth listener, never Dex.
  auth:
    publicUrl: https://cp.example.com
    grpcAddress: cp.example.com:443
    tls:
      secretName: tmprl-auth-tls # omit to use the serving certificate
  dex:
    # Exactly Dex's config.issuer: auth.publicUrl plus /auth.
    issuer: https://cp.example.com/auth
    # Dex's in-cluster web endpoint, https with the path /auth.
    webUrl: https://dex.dex.svc:5554/auth
    grpcAddr: dex.dex.svc:5557
    apiClient:
      secretName: dex-api-client-tls
    # Dex's placeholder connector, which the control plane didn't create.
    ignoredConnectors: [local]
  bootstrap:
    platform:
      issuer: https://ops-idp.example.com
      clientId: tmprl-broker
      clientSecret:
        secretName: tmprl-platform-client
        key: client-secret
      adminClaims:
        - groups=tmprl-platform-admins
  oidc:
    # Hosts that may resolve to private addresses: any in-cluster upstream
    # issuer. dex.webUrl's host needn't be listed.
    allowedPrivateHosts: []
```

The control plane verifies tokens with keys it fetches from `controlplane.dex.webUrl` plus `/keys`, Dex's in-cluster
endpoint, so it never needs to reach the public issuer (no split DNS). That host is allowed to resolve to a private
address for the key fetch alone, so don't list it in `controlplane.oidc.allowedPrivateHosts`. It also needs to trust the
certificate Dex serves at `controlplane.dex.webUrl` (`controlplane.oidc.ca`, if it isn't publicly trusted). Tokens must
still carry `controlplane.dex.issuer` as their issuer. The bootstrap Job gets the same Dex settings and private hosts as
the server, so they can't disagree. No connector, the bootstrap one included, may use Dex's own hosts
(`controlplane.dex.issuer`'s or `controlplane.dex.webUrl`'s) as its issuer, even if they're listed.

An in-cluster upstream issuer needs two more things. Dex's own egress must reach it, so add an explicit egress rule for
it to the NetworkPolicy (see `dex-networkpolicy.example.yaml`, where the private ranges are blocked); listing the host
alone doesn't open that path. And a host in `allowedPrivateHosts` is accepted for every account admin's
`CreateProvider`, not just the platform's connector, so listing one lets any account register a connector that points at
it. List only hosts you are willing to expose that way. `values.yaml` documents every other setting (replicas, Service
types, `trustReloadInterval`, the denylist).

The data plane limits how fast each site may call it, with `dataplane.rateLimit` (2 requests a second and a burst of 20
by default; `perSecond: 0` turns it off). The limit is per data plane replica, in memory, so each replica a site's calls
reach allows it that much again. A site over the limit gets `ResourceExhausted`: its `Site`'s `Heartbeating` condition
(and `Ready`) goes `False` with reason `HeartbeatFailed` and the message
`heartbeat failed: ResourceExhausted: too many requests, slow down`. It recovers on its own once the site's calls slow
down, with no action needed.

## 4. Install

Dex must be up first: the bootstrap Job calls its gRPC API.

```sh
helm install tmprl charts/tmprl-connector-api -n tmprl-system -f values.yaml
```

Before the Deployments change, Helm runs two Jobs in order:

1. `controlplane-migrate` (`controlplane migrate up`) applies the database migrations.
2. `controlplane-bootstrap` (`controlplane bootstrap`) creates the `platform` account and puts its Dex connector,
   `platform.bootstrap`, and client, `acct-platform`, in Dex, from `controlplane.bootstrap.platform`. It retries up to
   `backoffLimit` times and fails the release after `activeDeadlineSeconds` (5 minutes by default), e.g. if it can't
   reach Dex.

The control plane refuses to start until both have run, and refuses a Dex older than v2.46.1.

## 5. Check it worked

1. Both Jobs completed: `kubectl -n tmprl-system get jobs`. A failed Job's logs say why, e.g. an unreachable database or
   Dex, or an invalid issuer.
2. Both servers and the control plane's worker are ready. Their health ports serve `/readyz` (8081 for the control
   plane, 8082 for its worker, 9081 for the data plane); the Pods' readiness probes use them. The worker is only ready
   once it reaches Temporal.
3. A global admin can call the control plane. Sign in to the platform account as someone with the admin claim (see
   [Conventions](../README.md#conventions)), check your roles, then list the platform account's providers:

   ```sh
   ctl login --account platform --url <auth publicUrl>
   ctl whoami
   ctl admin providers list --account platform
   ```

   `whoami` should list `GLOBAL_ADMIN`, and the list should include `platform.bootstrap`. `ctl login` checks your roles
   as its last step, so `Unauthenticated` shows up there rather than at `admin providers list`. It means the token's
   `iss` isn't `controlplane.dex.issuer`, it wasn't issued to `acct-platform`, or its user matches none of the admin
   claims (the platform connector requires one).

Next: [adding a new customer](adding-a-customer.md).

## Upgrades

`helm upgrade` reruns both Jobs. The chart owns the bootstrapped connector: each upgrade resets its role claims and
`requireRoleClaim` to the values above, discarding changes made through the API. Manage any other platform providers
through the API.

This release makes Temporal a hard requirement for both planes, including releases that run only the data plane. Set
`temporal.hostPort` (a reachable Temporal frontend) and `temporal.namespace` before `helm upgrade`, or the chart refuses
to render. The control plane also runs a worker Deployment now, so expect an extra pod once the upgrade finishes.

The release that adds Temporal access for tasks also changes how a heartbeat's tasks cross Temporal (a delivered
manifest is now bytes). Running site workflows can't replay under the new worker, and an old data plane misreads the new
worker's replies. Roll out the control plane's worker and the data plane together, then terminate every running site
workflow; each restarts on its site's next heartbeat:

```sh
temporal workflow terminate --namespace <temporal.namespace> \
  --query 'WorkflowType="Site" AND ExecutionStatus="Running"' \
  --reason "site workflow payload change" --yes
```

This release orders shutdown as a 25s drain (the `shutdownTimeout` default), a 30s stop budget, and a 40s kill. The kill
is the new `terminationGracePeriodSeconds` value, set on the control plane, worker, and data plane Deployments. This
breaks values files that set `shutdownTimeout` to 30s or more (the old default): the control plane now refuses to start,
and `helm upgrade` doesn't catch it, so the new pods crash-loop and the rollout stalls. Set it under 30s or remove it.
Keep `terminationGracePeriodSeconds` longer than 30s and longer than `shutdownTimeout`. During a rolling upgrade a
heartbeat can fail briefly while old and new workers mix; the site retries on its next heartbeat, and no workflows need
terminating.

The release that stores site health adds a migration (site health columns and a `site_health_events` table; the chart's
migration Job applies it) and gives the site workflow a timer for sites that go quiet. Running site workflows can't
replay under the new worker, so once the worker is upgraded, terminate them; each restarts on its site's next heartbeat:

```sh
temporal workflow terminate --namespace <temporal.namespace> \
  --query 'WorkflowType="Site" AND ExecutionStatus="Running"' \
  --reason "site health timer" --yes
```

Upgrading from a release that kept identity providers in the control plane's database is a breaking change, and not a
rolling one: its migration drops the providers' table, which the old release's pods still read. The chart and server
also refuse the old settings. See "Upgrading to the Dex broker" in `.github/CONTRIBUTING.md` for the whole procedure; in
short:

1. Deploy Dex (step 1) and create the new Secrets (step 2).
2. Scale the control plane to zero:

   ```sh
   kubectl -n tmprl-system scale deployment/tmprl-tmprl-connector-api-controlplane --replicas=0
   ```

3. `helm upgrade` with the new values. Its Jobs apply the migrations and bootstrap the platform connector.
4. Scale the control plane back up to `controlplane.replicaCount` (1 by default) and wait until it's ready:

   ```sh
   kubectl -n tmprl-system scale deployment/tmprl-tmprl-connector-api-controlplane --replicas=1
   kubectl -n tmprl-system rollout status deployment/tmprl-tmprl-connector-api-controlplane
   ```

5. Recreate each account's providers ([adding a new customer](adding-a-customer.md), step 2).

## Certificate rotation

The servers pick up renewed Secrets without a restart: the serving certificates and the issuing CA when their files
change, and the client root bundle every `trustReloadInterval`. Kubernetes updates a mounted Secret's files within about
a minute of the Secret changing.

> [!TIP] **With cert-manager**, renewals happen on their own. What each one affects:
>
> - **Serving certificates**: nothing for clients, as long as they trust the issuer.
> - **Issuing CA**: certificates it already signed keep working, since they chain to the same root. New ones come from
>   the renewed CA.
> - **Root**: if the renewed root has a new key, every existing client chain stops verifying, because the data plane
>   trusts only the bundle in `dataplane.clientCA`. Give the root a long `duration` and plan its rotation: put the old
>   and new roots in one bundle Secret, re-issue the issuing CA from the new root, let sites renew, then drop the old
>   root.

## Separate Temporal credentials per plane

By default both planes share the top-level `temporal` block, so they authenticate to Temporal as one identity. To give
each plane its own, set `controlplane.temporal` (used by the control plane server and worker) and/or
`dataplane.temporal` (used by the data plane). Each has the same shape as `temporal`:

```yaml
temporal: # used by any plane with no block of its own
  hostPort: temporal-frontend.temporal.svc:7233
  namespace: tmprl

dataplane:
  temporal: # replaces the block above for the data plane
    hostPort: temporal-frontend.temporal.svc:7233
    namespace: tmprl
    tls:
      enabled: true
      secretName: tmprl-dataplane-temporal-tls
      caCert: true
      clientCert: true
```

- A plane's block replaces the top-level one wholesale. Nothing is merged field by field, so it needs its own `hostPort`
  and `namespace`, and one plane's certificate is never paired with another's key.
- A plane with no block of its own renders exactly what it did before.
- A pod mounts only the Secrets of the block it uses. The data plane never mounts the control plane's, and the control
  plane never mounts the data plane's.
- The chart's checks apply to whichever block each enabled plane uses, and name it in the error
  (`dataplane.temporal.hostPort is required`).

### Why bother

The data plane only needs to send updates to workflows (starting one when it isn't running, through update-with-start)
and wait for the results. It never needs to run a workflow or an activity. But a Temporal Cloud namespace role can't
express that: a role that lets an identity start workflows and send updates also lets it poll the task queue, so a
stolen data plane credential could poll `tmprl-controlplane`, take workflow tasks, and respond to them. Enforcing the
split needs a custom `authorization.Authorizer`, which only a self-hosted Temporal server supports. With Temporal Cloud,
separate credentials still limit the blast radius of a leak and let you revoke one plane without the other, but they
don't stop the data plane from polling.

### The self-hosted authorizer recipe

Give the data plane its own identity (a client certificate with its own subject, say), and have the server's authorizer
allow it only these WorkflowService calls in the tmprl namespace:

- `GetSystemInfo`: the SDK sends it once, before the client's first call (the client is lazy, so not at startup).
- `ExecuteMultiOperation`: `Heartbeat` and `Report` send update-with-start, a start plus an update in one call.
- `PollWorkflowExecutionUpdate`: the update handle's `Get` sends it when the update's result isn't in the
  `ExecuteMultiOperation` reply.

The data plane calls nothing else. In particular, it never starts a workflow except through update-with-start, and never
signals or terminates one: those (`StartWorkflowExecution`, `SignalWorkflowExecution`, `TerminateWorkflowExecution`) are
the control plane's. Deny everything else to the data plane's identity, and name these explicitly in your tests:

- `PollWorkflowTaskQueue` and `PollActivityTaskQueue`;
- every `Respond*` call (`RespondWorkflowTaskCompleted`, `RespondWorkflowTaskFailed`, `RespondActivityTaskCompleted`,
  and the rest);
- the namespace, operator, and admin services.

`DescribeNamespace` is issued only by workers, so the data plane doesn't need it. The control plane server and worker
keep whatever access they have now. Both start and signal workflows, so don't narrow either to polling: the server
starts, signals, and terminates workflows; the worker polls and responds, starts the sweeper and the task workflows it
restarts, and signals task workflows when a site's status changes. A worker that can't start or signal fails sweeps and
nudges, so tasks stall until they expire. The data plane's list comes from the SDK v1.52.0 calls behind
`sitewf.Client.Heartbeat` and `taskwf.Client.Report`. If you upgrade the SDK or change what the data plane calls,
rederive it before you tighten the authorizer, because a call you miss fails the data plane's heartbeats with
`PermissionDenied`.

Here is a sketch of the authorizer, to adapt to your server's claim mapper and version. It hasn't been tested. It
matches the full method names the server puts in `CallTarget.APIName`, and requires the tmprl namespace on the calls
that name one.

```go
package authz

import (
	"context"

	"go.temporal.io/server/common/authorization"
)

// dataPlaneSubject is the Subject your ClaimMapper sets for the data plane's
// client certificate.
const dataPlaneSubject = "tmprl-dataplane"

// The server sets CallTarget.APIName to the full gRPC method, so match the
// whole name: it also pins the service. The value is whether the call must
// name the tmprl namespace (GetSystemInfo carries none).
var dataPlaneAllowed = map[string]bool{
	"/temporal.api.workflowservice.v1.WorkflowService/GetSystemInfo":               false,
	"/temporal.api.workflowservice.v1.WorkflowService/ExecuteMultiOperation":       true,
	"/temporal.api.workflowservice.v1.WorkflowService/PollWorkflowExecutionUpdate": true,
}

// tmprlNamespace is the Temporal namespace the planes use. Set it to yours:
// the chart's temporal.namespace (or a plane's own temporal.namespace),
// which is "default" unless you set it.
const tmprlNamespace = "tmprl"

type authorizer struct {
	next authorization.Authorizer // your existing rules, for everyone else
}

func (a authorizer) Authorize(
	ctx context.Context,
	claims *authorization.Claims,
	target *authorization.CallTarget,
) (authorization.Result, error) {
	if claims == nil || claims.Subject != dataPlaneSubject {
		return a.next.Authorize(ctx, claims, target)
	}

	// Fail closed: allow only a listed method, and for those that name a
	// namespace, only the tmprl one.
	needsNamespace, listed := dataPlaneAllowed[target.APIName]
	if listed && (!needsNamespace || target.Namespace == tmprlNamespace) {
		return authorization.Result{Decision: authorization.DecisionAllow}, nil
	}

	return authorization.Result{
		Decision: authorization.DecisionDeny,
		Reason:   "the data plane may only start and update workflows through update-with-start",
	}, nil
}
```

The recipe stops polling and responding, not impersonation. With `ExecuteMultiOperation`, a stolen data plane credential
can still send update-with-start to any site or task workflow ID, which would let it read another site's deliveries or
forge reports. An authorizer can narrow that further by inspecting `target.Request` (the workflow ID prefix, the
workflow type, the task queue). If you do, allow only workflow IDs starting `site/` with workflow type `Site`, and
`task/` with type `Task`, on the `tmprl-controlplane` task queue. Pair each prefix with its type and deny every other
ID: otherwise a stolen data plane credential could update-with-start a workflow the planes rely on under a bogus type,
such as `task-sweeper` (the sweeper's ID). No worker can run that workflow, but it counts as running, so every worker's
start of the sweeper (which uses the existing run) quietly does nothing, and sweeping stops until someone terminates it.

Once it's in place, check it from the data plane's identity: a heartbeat succeeds, and `PollWorkflowTaskQueue` against
the task queue returns `PermissionDenied`.

## If global admins are locked out

The API refuses to delete or strip the platform account's last admin-capable provider, so this usually means the
upstream identity provider changed (e.g. a renamed group). Fix `controlplane.bootstrap.platform` and run `helm upgrade`:
the bootstrap Job restores the `platform.bootstrap` connector. Without Helm, run bootstrap yourself, with
`$DATABASE_URL` and `$PLATFORM_CLIENT_SECRET` set:

```sh
controlplane bootstrap \
  --platform-issuer https://ops-idp.example.com \
  --platform-client-id tmprl-broker \
  --platform-admin-claim groups=tmprl-platform-admins \
  --dex-issuer https://cp.example.com/auth --dex-web-url https://dex.dex.svc:5554/auth \
  --dex-grpc-addr dex.dex.svc:5557 \
  --dex-ca-file ca.crt --dex-cert-file tls.crt --dex-key-file tls.key
```
