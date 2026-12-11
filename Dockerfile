# syntax=docker/dockerfile:1

# One build stage per binary, so BuildKit only compiles what the requested
# target needs. Targets: operator (the default, so it must stay last),
# controlplane, dataplane, and task-get-site-details.

FROM golang:1.27 AS base

ARG TARGETOS
ARG TARGETARCH

# Build info embedded into internal/build. Required: images are the real artifacts.
# `dev image` fills these in from git.
ARG VERSION
ARG COMMIT
ARG BUILD_TIME

WORKDIR /src

RUN if [ -z "$VERSION" ] || [ -z "$COMMIT" ] || [ -z "$BUILD_TIME" ]; then \
      echo "error: VERSION, COMMIT, and BUILD_TIME build args are required (use 'dev image')" >&2; \
      exit 1; \
    fi

ENV CGO_ENABLED=0 \
    GOOS=${TARGETOS:-linux} \
    GOARCH=${TARGETARCH} \
    LDFLAGS="-s -w \
      -X github.com/pseudomuto/tmprl-connector/internal/build.Version=${VERSION} \
      -X github.com/pseudomuto/tmprl-connector/internal/build.Commit=${COMMIT} \
      -X github.com/pseudomuto/tmprl-connector/internal/build.BuildTime=${BUILD_TIME}"

# Download modules first so they're cached unless go.mod/go.sum change.
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

# Shared packages only; each binary's own dirs are copied in its stage.
COPY internal/ internal/

FROM base AS build-operator
# The operator is a data plane client, so it needs the data plane's generated
# API code, but not its server.
COPY dataplane/api/ dataplane/api/
COPY operator/ operator/
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -ldflags="$LDFLAGS" -o /out/operator ./operator/cmd/operator && \
    go build -trimpath -ldflags="$LDFLAGS" -o /out/monitor ./operator/cmd/monitor

FROM base AS build-controlplane
COPY controlplane/ controlplane/
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -ldflags="$LDFLAGS" -o /out/controlplane ./controlplane/cmd/server

FROM base AS build-dataplane
COPY dataplane/ dataplane/
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -ldflags="$LDFLAGS" -o /out/dataplane ./dataplane/cmd/server

FROM base AS build-task-get-site-details
# Tasks run in a site's cluster and import nothing from the planes or the
# operator, so only tasks/ is copied (and the shared internal/ from base).
COPY tasks/ tasks/
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -ldflags="$LDFLAGS" -o /out/get-site-details ./tasks/cmd/get-site-details

FROM gcr.io/distroless/static:nonroot AS controlplane
COPY --from=build-controlplane /out/controlplane /controlplane
USER 65532:65532
ENTRYPOINT ["/controlplane"]

FROM gcr.io/distroless/static:nonroot AS dataplane
COPY --from=build-dataplane /out/dataplane /dataplane
USER 65532:65532
ENTRYPOINT ["/dataplane"]

FROM gcr.io/distroless/static:nonroot AS task-get-site-details
COPY --from=build-task-get-site-details /out/get-site-details /get-site-details
USER 65532:65532
ENTRYPOINT ["/get-site-details"]

FROM gcr.io/distroless/static:nonroot AS operator
COPY --from=build-operator /out/operator /operator
# The site health monitor ships in the same image; the chart runs it as
# /monitor in the monitor namespace.
COPY --from=build-operator /out/monitor /monitor
USER 65532:65532
ENTRYPOINT ["/operator"]
