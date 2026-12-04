# Deploys our services into the local kind cluster and keeps them up to date as
# the code changes: the control plane (with its database migrations and
# Temporal worker), the data plane, the broker Dex (from Dex's own chart) and
# the upstream Dex that plays a customer's IdP, and the operator. `dev up`
# creates the cluster and its static infrastructure (cert-manager, the PKI,
# Temporal, Postgres) first; see scripts/dev-cluster.sh.
#
#   dev tilt      tilt up: deploy, then rebuild and redeploy on every change
#   tilt ci       deploy once and exit when everything is ready (or fails)
#
# Dev only: never point this at a real cluster.

allow_k8s_contexts("kind-tmprl-connector")

# The Dockerfile refuses to build without real build info.
build_args = {
    "VERSION": str(local("git describe --tags --always --dirty", quiet=True)).strip(),
    "COMMIT": str(local("git rev-parse HEAD", quiet=True)).strip(),
    "BUILD_TIME": str(local("date -u +%Y-%m-%dT%H:%M:%SZ", quiet=True)).strip(),
}

# Rebuild only when something an image is built from changes: the shared
# packages (which every image's base stage copies) plus each binary's own
# dirs. A plane's dir holds its protos, cmd/server, and internal/api.
go_deps = ["go.mod", "go.sum", "internal", "Dockerfile"]

def image(ref, target, extra_deps):
    docker_build(
        ref,
        ".",
        target = target,
        build_args = build_args,
        only = go_deps + extra_deps,
    )

image("tmprl-controlplane", "controlplane", ["controlplane"])
image("tmprl-dataplane", "dataplane", ["dataplane"])
image("tmprl-connector", "operator", ["operator", "dataplane/api"])

# The broker Dex, from Dex's own chart (https://github.com/dexidp/helm-charts),
# pulled once into hack/cluster/.charts (gitignored). After changing the
# version, delete hack/cluster/.charts so it's pulled again.
DEX_CHART_VERSION = "0.26.0"
local(
    "[ -d hack/cluster/.charts/dex ] || helm pull dex --repo https://charts.dexidp.io" +
    " --version %s --untar --untardir hack/cluster/.charts" % DEX_CHART_VERSION,
    quiet = True,
)
k8s_yaml(helm(
    "hack/cluster/.charts/dex",
    name = "dex",
    namespace = "tmprl-system",
    values = ["hack/cluster/dex-values.yaml"],
))

k8s_yaml(kustomize("hack/cluster/app"))
k8s_yaml(helm(
    "charts/tmprl-connector-api",
    name = "tmprl-connector-api",
    namespace = "tmprl-system",
    values = ["hack/cluster/api-values.yaml"],
))
k8s_yaml(helm(
    "charts/tmprl-connector",
    name = "tmprl-connector",
    namespace = "tmprl-system",
    set = [
        "image.pullPolicy=IfNotPresent",
        # The in-cluster data plane, whose dev serving certificate chains to
        # the dev root (hack/cluster/infra/pki.yaml).
        "dataplane.address=tmprl-connector-api-dataplane.tmprl-system.svc:9443",
        "dataplane.ca.secretName=dev-root-ca",
        "dataplane.ca.key=tls.crt",
        # The sample Site's tasks run there (hack/cluster/tasks.yaml).
        "tasks.namespace=tmprl-tasks",
    ],
))
k8s_yaml("hack/cluster/tasks.yaml")
k8s_yaml("operator/config/samples/site.yaml")

k8s_resource("dex", labels = ["identity"])
k8s_resource("upstream-dex", labels = ["identity"])
# helm() renders the chart like `helm template`, so the migration Job's Helm
# hook annotations do nothing here: Tilt runs it as an ordinary Job (again on
# every control plane image rebuild), and the server, which refuses to start
# on an unmigrated database, waits for it. The bootstrap Job (the platform
# account and its Dex connector) has the same problem, and has to run after
# the migrations and once Dex is up, so it depends on both here instead of on
# a hook weight. The server needs Dex and the platform account to start.
k8s_resource("tmprl-connector-api-controlplane-migrate", labels = ["api"])
k8s_resource(
    "tmprl-connector-api-controlplane-bootstrap",
    labels = ["api"],
    resource_deps = ["dex", "tmprl-connector-api-controlplane-migrate"],
)
k8s_resource(
    "tmprl-connector-api-controlplane",
    labels = ["api"],
    resource_deps = ["dex", "tmprl-connector-api-controlplane-bootstrap"],
)
# The worker, like the server, refuses to start on an unmigrated database.
k8s_resource(
    "tmprl-connector-api-controlplane-worker",
    labels = ["api"],
    resource_deps = ["tmprl-connector-api-controlplane-migrate"],
)
k8s_resource("tmprl-connector-api-dataplane", labels = ["api"])
k8s_resource("tmprl-connector", labels = ["operator"])
