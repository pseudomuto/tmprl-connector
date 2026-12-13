# Deploying the operator and registering a site

**Who:** an account admin at the customer (a user whose token carries the admin role claim on their account's identity
provider). **Result:** a site in your account, its certificate in your cluster, and the operator sending heartbeats to
the data plane for it and renewing the certificate before it expires.

## Before you start

From your platform admin (see [adding a new customer](../admin/adding-a-customer.md)):

- your account ID, e.g. `k3x9q`;
- the control plane's auth URL (its `auth.publicUrl`, e.g. `https://cp.example.com`) and the data plane URL (`$DP`, e.g.
  `https://dp.example.com:443`);
- the CA certificate the control plane's and data plane's serving certificates chain to, if they aren't publicly trusted
  (`ca.pem` below).

You also need:

- `ctl`, the command line client (see [Conventions](../README.md#conventions) for installing it);
- `kubectl` and `helm` access to the cluster the operator runs in;
- [`buf`](https://buf.build/docs/installation/), only for the manual check in step 2.

## 1. Create the site and issue its certificate

Sign in first. `ctl login` opens your browser, signs you in through your identity provider as your account, and saves
the result as a context. Later commands use it and refresh the token themselves:

```sh
ctl login --account k3x9q --url https://cp.example.com --ca-file ca.pem
```

Leave out `--ca-file` if the control plane's certificate is publicly trusted. `ctl contexts` now lists the context, with
`*` in its `CURRENT` column.

The certificate is your site's identity on the data plane, and the operator in the site's cluster presents it. The
site's ID is a DNS label (lowercase letters, digits, and hyphens, at most 63 characters), e.g. `my-site`. Use the same
ID for the `Site` you create in step 5.

Create the site in your account first. The control plane only issues certificates for sites that exist:

```sh
ctl sites create my-site --description "Production cluster in us-east-1"
```

`AlreadyExists` means your account already has a site with that ID. List them with `ctl sites list`.

Issue its certificate. `ctl` generates the key on your machine; only a certificate signing request leaves it:

```sh
ctl sites issue-certificate my-site --out-dir .
```

This writes two files to `--out-dir`:

- `site.pem`: the leaf followed by the issuing CA. Present the whole file as the client certificate;
- `site-key.pem`: the private key, readable only by you (mode 0600).

It refuses to overwrite either file unless you pass `--force`. The server sets the certificate's identity itself, from
your token's account and the site ID; the request carries only the public key. If you'd rather generate the key
yourself, make a CSR and pass it with `--csr site.csr`; `ctl` then writes only `site.pem`.

Errors:

- `PermissionDenied`: your token isn't an account admin's, or the site or account is on the platform's denylist (the
  message says which).
- `NotFound`: your account has no site with that ID; create it first.
- `InvalidArgument`: the CSR isn't a valid PEM-encoded request, or its key is too weak (use ECDSA P-256 or stronger, or
  RSA 2048 or stronger).
- `login for context "k3x9q" expired; run: ctl login --account k3x9q`: your session ended and `ctl` couldn't renew it
  without a terminal (on a terminal it opens the browser login itself instead). Run the command it prints. It also adds
  `--url <url>` when the URL isn't the default, `--name <context>` when the context name isn't the account ID, and
  `--ca-file <path>` when you logged in with one.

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
kubectl create namespace tmprl-controller-system
kubectl -n tmprl-controller-system create secret tls my-site-tls --cert=site.pem --key=site-key.pem
```

`site.pem` must stay as the control plane returned it, the leaf followed by the issuing CA. Delete `site-key.pem` from
your machine once it's in the Secret.

The operator renews the certificate in this Secret before it expires, so don't manage the Secret with a tool that would
put the old certificate back (a GitOps sync or External Secrets, for example).

To replace the certificate later, for example after issuing a new one, update the Secret in place:

```sh
kubectl -n tmprl-controller-system create secret tls my-site-tls --cert=site.pem --key=site-key.pem \
  --dry-run=client -o yaml | kubectl apply -f -
```

## 4. Install the operator

The chart needs the data plane's address as `host:port`. If the data plane's serving certificate isn't publicly trusted,
put its CA (`ca.pem`) in a Secret and point the chart at it; only that key is mounted into the operator:

```sh
kubectl -n tmprl-controller-system create secret generic dataplane-ca --from-file=ca.crt=ca.pem

helm install tmprl-connector charts/tmprl-connector -n tmprl-controller-system \
  --set dataplane.address=dp.example.com:443 \
  --set dataplane.ca.secretName=dataplane-ca \
  --set dataplane.ca.key=ca.crt
```

Leave out the `dataplane.ca` settings for a publicly trusted data plane. The chart installs the `Site` and `Task` custom
resource definitions (`sites.tmprl.pseudomuto.com`, `tasks.tmprl.pseudomuto.com`), the operator Deployment, and a Role
that lets it read and update Secrets in its own namespace only. `values.yaml` covers the image, replicas, and resources.

The chart also creates the task namespace (`tmprl-controller-tasks`) and the site health monitor's namespace
(`tmprl-controller-monitoring`), both under Pod Security `restricted`, and runs the monitor. Nothing runs tasks or is
monitored until a `Site` opts in (steps 6 and 7). If you'd rather create those namespaces yourself, set
`createNamespaces=false`; Helm refuses to install over a namespace it didn't create.

`temporal.managedNamespaces` lists namespaces for managed Temporal clusters
([ADR-0016](../../adr/0016-managed-temporal-clusters-are-desired-state.md)). The chart keeps them on `helm uninstall`
(`helm.sh/resource-policy: keep`), so uninstalling never deletes a cluster or its data. Leave it empty for now: the
operator doesn't build clusters yet.

### Upgrading from a chart that didn't create namespaces

Earlier charts left tasks and the monitor off by default and asked you to create their namespaces. If you created either
namespace yourself, the upgrade fails with "exists and cannot be imported into the current release". Either keep
creating them yourself:

```sh
helm upgrade tmprl-connector charts/tmprl-connector -n tmprl-controller-system --reuse-values \
  --set createNamespaces=false
```

or let the release adopt them by adding Helm's ownership metadata to each before upgrading:

```sh
kubectl label namespace <name> app.kubernetes.io/managed-by=Helm
kubectl annotate namespace <name> meta.helm.sh/release-name=tmprl-connector \
  meta.helm.sh/release-namespace=tmprl-controller-system
```

An adopted namespace belongs to the release, so `helm uninstall` deletes it along with everything in it, including the
task ServiceAccount and RBAC you created there. Use `createNamespaces=false` to keep owning them.

If you upgrade with `--reuse-values` and never set `tasks.namespace` or `monitor.enabled`, those stay off; set them to
turn tasks and the monitor on.

Check it's running:

```sh
kubectl -n tmprl-controller-system rollout status deployment/tmprl-connector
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

## 6. Enable tasks (optional)

Tasks are jobs the platform runs in your cluster on your site's behalf: the operator picks them up from heartbeat
responses and runs each as a Kubernetes Job. The chart creates the task namespace (`tmprl-controller-tasks`, under Pod
Security `restricted`); tasks stay off until you turn them on for the `Site`. Ask your platform admin which task kinds
they'll run for you, and for each one its image (pinned by digest) and the permissions it declares (for example,
`update` on `secrets`).

The task namespace is separate from the operator's: the operator's namespace holds the site credentials, and the chart
refuses to use it for tasks.

Create the ServiceAccount every task runs as, and grant it, in the task namespace only, the permissions the kinds you
run declare. Every task writes its result to a Secret the operator creates for it, so it needs at least `update` on
`secrets`:

```yaml
apiVersion: v1
kind: ServiceAccount
metadata:
  name: tmprl-task
  namespace: tmprl-controller-tasks
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: tmprl-task
  namespace: tmprl-controller-tasks
rules:
  - apiGroups: [""]
    resources: ["secrets"]
    verbs: ["update"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: tmprl-task
  namespace: tmprl-controller-tasks
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: tmprl-task
subjects:
  - kind: ServiceAccount
    name: tmprl-task
    namespace: tmprl-controller-tasks
```

Never grant the task ServiceAccount anything in the operator's namespace (`tmprl-controller-system`), and don't bind it
to a ClusterRole with a ClusterRoleBinding: either would let a task read the site credentials. The operator checks each
task's declared permissions against this ServiceAccount before it runs the task, and fails the task if any is missing;
it never grants them itself.

The chart gives the operator a Role in `tmprl-controller-tasks` to manage its `Task`s, Jobs, result Secrets, and
Temporal credentials copies there (with `delete` on Secrets, for those copies only), and nowhere else.

Then turn tasks on for the `Site`, listing every image it may run and the ServiceAccount:

```yaml
spec:
  # ...
  tasks:
    serviceAccountName: tmprl-task
    allowedImages:
      - docker.io/library/busybox@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec
    # How long to keep a finished task's Task, Job, and result. Defaults to 24h; at least 1m.
    retention: 24h
```

`kubectl describe site my-site` shows `TasksEnabled` `True` once both are set. The next heartbeat tells the platform
which images the site allows; a task whose image isn't listed stays `BLOCKED` and never reaches the cluster.

The operator treats every task as untrusted. It runs a task only as a Job in the task namespace, under the `Site`'s
ServiceAccount, whatever the task asks for, and fails a task whose Job would run an image outside `allowedImages`, use
the host's network, PID, or IPC namespaces or ports, mount `hostPath`, Secret, or ConfigMap volumes, run privileged
containers, allow privilege escalation, or add capabilities. Pod Security `restricted` on the namespace backs that up.

Some limits are yours to set, because the operator doesn't:

- A `ResourceQuota` and a `LimitRange` on the task namespace bound a task's CPU and memory and how many Jobs run at
  once. Without them a task can use whatever the nodes have.
- Don't turn on namespace-level sidecar injection (for example `istio-injection=enabled`) for the task namespace.
  Injected containers aren't checked against `allowedImages`.
- Every `Site` in the cluster shares the task namespace, and a task ServiceAccount needs `update` on its Secrets, so
  tasks of different Sites can affect each other's results. Run one `Site` per cluster, or accept that.
- Tasks don't tolerate taints, so a cluster whose nodes are all tainted can't run them.

### Sharing Temporal access with tasks (optional)

Some task kinds need to reach your Temporal namespace or Prometheus. A task gets that access only when its kind asks for
it and your `Site` shares it, so the platform can't grant it alone. Put the credentials in a Secret in the operator's
namespace (`tmprl-controller-system`). The operator copies only these keys:

| Key                  | Holds                                |
| -------------------- | ------------------------------------ |
| `tls.crt`, `tls.key` | client certificate for Temporal mTLS |
| `ca.crt`             | CA bundle for the Temporal server    |
| `token`              | bearer token for a custom authorizer |
| `prometheus-token`   | bearer token for Prometheus          |
| `prometheus-ca.crt`  | CA bundle for Prometheus             |

Then add `spec.temporal` to the `Site`:

```yaml
spec:
  # ...
  temporal:
    hostPort: temporal-frontend.temporal.svc:7233
    serverName: temporal-frontend.temporal.svc
    tls: true
    credentialsSecretName: my-site-temporal
    # Only containers running one of these images get access. Each must also be in tasks.allowedImages.
    # List only purpose-built task images, never general-purpose or shell images.
    allowedImages:
      - registry.example.com/tmprl/get-site-details@sha256:<digest>
    prometheus:
      url: https://prometheus.example.com
      # Label matchers only (no braces), added to every query the task makes.
      selector: 'cluster="prod"'
```

Omit `credentialsSecretName` to share the connection settings as env only, with no credentials. The `selector` picks
this cluster's series out of a Prometheus that scrapes several; it isn't access control.

How it works:

- The gate: a container gets access only if its image is exactly one of `temporal.allowedImages`. A task that asks for
  access when `spec.temporal` is missing, no container's image is listed, or the Secret is missing or empty fails
  without running.
- A gated container's env, files, and name resolution are the operator's alone. A task fails without running if its
  manifest sets env, a command, or mounts on a gated container, sets any `TMPRL_` variable on any container, or changes
  the pod's DNS settings or host aliases.
- The operator copies the recognized keys into a Secret named `task-<id>-temporal` in the task namespace, mounts it
  read-only in gated containers at `/var/run/tmprl/temporal`, and sets `TMPRL_TEMPORAL_*` and `TMPRL_PROMETHEUS_*` env.
  It deletes the copy when the Job finishes or is deleted. Editing the source Secret doesn't change a running task.
- The task namespace `Role` the chart creates includes `delete` on Secrets, for that copy only.
- Never grant the task ServiceAccount `get` or `list` on Secrets. A task could then read the copy, and every other
  Secret in the namespace. `update` is all a task needs to write its result.

Each task is a `Task` in the task namespace, named for its ID, with a Job named `task-<id>` and a result Secret named
`task-<id>-result`. Watch them with `kubectl -n tmprl-controller-tasks get tasks`.

Your platform admin creates tasks; you can see every task on your account's sites, with its state and reason, as an
account user:

```sh
ctl tasks list
ctl tasks list --site <site-id> --state failed
ctl tasks get <task-id> -o json
```

`list` shows the newest first. A task's result, when its kind has one, is in the `-o json` output as `.task.result`. A
`BLOCKED` task's reason says what to change on your side: `site has tasks disabled` means the `Site` has no `spec.tasks`
(or the operator has no task namespace), and `site doesn't allow <images>` means the image isn't in `allowedImages`.

What each kind does:

| Kind   | What it does                                                                                                                                                        | Needs                                                                                             |
| ------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------- |
| `noop` | Runs the image the control plane's `tasks.images.noop` names (busybox in the local setup) as a non-root user and exits, to prove the site can run tasks. No result. | `update` on `secrets` in the task namespace (the permission every task needs to write its result) |

## 7. Turn on site health monitoring (optional)

The site health monitor checks your Temporal cluster every 15 seconds and reports what it finds to the platform and to
your account's users. It runs in its own namespace, and the operator copies each monitored Site's Temporal credentials
there, so the monitor never reads the operator's namespace or your site's certificate.

The chart runs the monitor in `tmprl-controller-monitoring` by default (it can't be the operator's or the task
namespace). Opt each `Site` in. It needs `spec.temporal`, set up as in
[Sharing Temporal access with tasks](#sharing-temporal-access-with-tasks-optional), though `allowedImages` (and tasks)
are optional when only the monitor uses it:

```yaml
spec:
  temporal:
    hostPort: temporal-frontend.temporal.svc:7233
    credentialsSecretName: gcp-us-east1-001-temporal # optional
    prometheus: # optional; without it, the metric checks report UNKNOWN
      url: https://prometheus.example.com
      selector: 'cluster="prod"'
  monitoring:
    enabled: true
```

Within a few runs, `kubectl get sitehealth <site> -o yaml` lists each check:

| Check         | Healthy when                                                                                                                                                                                                                                                                                   |
| ------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `frontend`    | the frontend answers; one that can't be reached in time is unhealthy                                                                                                                                                                                                                           |
| `membership`  | frontend, history, and matching each have members, and no history host saw more than 10 membership changes in 5m                                                                                                                                                                               |
| `persistence` | p99 persistence latency is at most 1s (unhealthy over 5s) and errors at most 1% (unhealthy over 10%)                                                                                                                                                                                           |
| `shards`      | no shards moved between running hosts in the last 5m, given up or taken over (unhealthy when they all did); a crashed host shows up through the hosts that take over its shards, but a restart of a single history host or of the whole cluster doesn't (`membership` covers a history outage) |
| `backlog`     | the oldest task queue backlog is at most 60s old (unhealthy over 300s)                                                                                                                                                                                                                         |

The Temporal credentials need permission to call `GetSystemInfo` and the admin API's `DescribeCluster`; without the
latter, `membership` reports `UNKNOWN`. If the Prometheus scrapes more than one Temporal cluster, set
`prometheus.selector` to this cluster's series: an empty selector matches every series, so the metric checks would
report another cluster's numbers.

A check gets worse as soon as a run sees it, but only shows recovered after three runs in a row agree. `UNKNOWN` means
the monitor couldn't evaluate it: its reason says why (Prometheus isn't configured, it has no metrics for this cluster,
the credentials copy isn't there yet, and so on), and `kubectl describe site <site>` shows an event when the operator
can't make the copy.

The operator relays each Site's latest results on its heartbeat, and its `Monitoring` condition says how that's going:
`MonitorReporting` when it relays them, `MonitorStale` when they're over a minute old (the monitor stopped, so the
platform sees the monitor as unknown), `MonitorNotReporting` before the first results, and `SlowHeartbeat` when
`spec.heartbeatInterval` is over a minute, which makes the relayed health read as stale. It doesn't affect `Ready`.

Your account's admins see each site's health in the control plane: `GetSite` (and `ListSites`) return it with each
check, and `ListSiteHealthEvents` lists its changes, newest first, for the last 90 days. With `ctl`,
`ctl sites health <site>` shows the checks and `ctl sites events <site>` the changes; `ctl sites list` has a `HEALTH`
column. A site not heard from in over three minutes reads as `UNKNOWN` "no contact".

Turning the monitor off in the chart leaves the copies in its namespace, so delete the namespace too.

## Troubleshooting

`kubectl describe site my-site` shows these conditions: `Heartbeating`, `CertificateRenewed` (once a renewal has been
attempted), `TasksEnabled`, `TasksDelivered` (while tasks are on), and `Ready`, which is `False` with the reason below
when anything is wrong. The operator's logs (`kubectl -n tmprl-controller-system logs deployment/tmprl-connector`) have
the details.

| `Ready` reason       | What it means                                                                                                                                                                                                                                                                                                                                          | What to do                                                                                                                                                                                                                           |
| -------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `CredentialsInvalid` | The Secret is missing, or doesn't hold a usable certificate and key: no `tls.key`, a key that doesn't match, a chain that isn't the leaf then the issuing CA, or an expired certificate. The message says which.                                                                                                                                       | Fix or replace the Secret (step 3). For an expired certificate, issue a new one (step 1). The operator picks up the change at once.                                                                                                  |
| `SiteMismatch`       | The certificate is for a different site than the `Site`'s name.                                                                                                                                                                                                                                                                                        | Issue a certificate for this site's ID, or point `credentialsSecretName` at the right Secret.                                                                                                                                        |
| `HeartbeatFailed`    | The data plane refused or didn't answer the heartbeat. The message has the gRPC code: `Unavailable` usually means it can't be reached or rejected the certificate at the handshake (for example, the site is denied). `ResourceExhausted: too many requests, slow down` means the site called faster than the data plane's per-site rate limit allows. | Check `dataplane.address` and `dataplane.ca`, and that the manual check in step 2 still works. A rate-limited site recovers on its own once its calls slow down; if it keeps happening, ask your platform admin, who sets the limit. |
| `RenewalFailed`      | Renewing the certificate failed, or the operator couldn't write the renewed one to the Secret. Heartbeats continue with the current certificate until it expires.                                                                                                                                                                                      | Fix the cause in the message. If the certificate is close to expiring, issue a new one (step 1) and replace the Secret (step 3).                                                                                                     |

`TasksEnabled` doesn't affect `Ready`. When it's `False`, its reason says what's missing:

| `TasksEnabled` reason | What it means                                                          | What to do                               |
| --------------------- | ---------------------------------------------------------------------- | ---------------------------------------- |
| `NoTaskNamespace`     | The operator has no task namespace, so no `Site` runs tasks.           | Set `tasks.namespace` (step 6).          |
| `NotConfigured`       | The operator has a task namespace, but the `Site` has no `spec.tasks`. | Add `spec.tasks` to the `Site` (step 6). |

`TasksDelivered` is `False` with the reason `DeliveryFailed` when the operator couldn't create a `Task` or cancel one
that the last heartbeat named; the message counts them and the operator's logs have the cause. It doesn't affect
`Ready`: the platform sends them again on the next heartbeat.

A task the operator fails before its Job runs (a manifest it refuses, or a permission the task ServiceAccount lacks) has
the reason in its `Task`'s `status.reason`, and the platform shows the same reason for the task. A `Task` whose
`Reported` condition is `False` couldn't report to the data plane; its message says why.

## Revoking access

- **Lost or leaked key:** ask your platform admin to deny the whole site (`site k3x9q/my-site`). Denying only the
  certificate's fingerprint isn't enough, since a holder of the key could renew it. Then create a site with a new ID and
  issue its certificate (step 1); the denied ID stays denied.
- **Removing the site:** ask your platform admin to deny the site (`site k3x9q/my-site`), then delete the `Site`
  resource, which stops its heartbeats, and delete the site from your account with `ctl sites delete my-site`. On a
  terminal it asks `Delete site "my-site"? [y/N]`; without one (a script, CI) it refuses unless you pass `--yes`.
  Deleting alone revokes nothing: the data plane can't see that the site is gone, so whoever holds its key can keep
  renewing the certificate indefinitely until the site is denied.
