# Deploys our services into the local kind cluster and keeps them up to date as
# the code changes: the control plane (and its database migrations), the data
# plane, the dev OIDC issuers, and the operator. `dev up` creates the cluster
# and its static infrastructure (cert-manager, the PKI, Temporal, Postgres)
# first; see scripts/dev-cluster.sh.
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
image("tmprl-devoidc", "devoidc", ["hack/devoidc"])
image("tmprl-connector", "operator", ["operator"])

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
    set = ["image.pullPolicy=IfNotPresent"],
))
k8s_yaml("operator/config/samples/site.yaml")

k8s_resource("devoidc", labels = ["identity"])
# helm() renders the chart like `helm template`, so the migration Job's Helm
# hook annotations do nothing here: Tilt runs it as an ordinary Job (again on
# every control plane image rebuild), and the server, which refuses to start
# on an unmigrated database, waits for it. The bootstrap Job (the platform
# account and its provider) has the same problem, and has to run after the
# migrations, so it depends on them here instead of on a hook weight.
k8s_resource("tmprl-connector-api-controlplane-migrate", labels = ["api"])
k8s_resource(
    "tmprl-connector-api-controlplane-bootstrap",
    labels = ["api"],
    resource_deps = ["tmprl-connector-api-controlplane-migrate"],
)
k8s_resource(
    "tmprl-connector-api-controlplane",
    labels = ["api"],
    resource_deps = ["devoidc", "tmprl-connector-api-controlplane-bootstrap"],
)
k8s_resource("tmprl-connector-api-dataplane", labels = ["api"])
k8s_resource("tmprl-connector", labels = ["operator"])
