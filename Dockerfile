# syntax=docker/dockerfile:1

# One build stage per binary, so BuildKit only compiles what the requested
# target needs. Targets: operator (the default, so it must stay last),
# controlplane, dataplane, and devoidc (local dev only, see hack/devoidc).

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
COPY operator/ operator/
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -ldflags="$LDFLAGS" -o /out/operator ./operator/cmd/operator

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

FROM base AS build-devoidc
COPY hack/ hack/
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -o /out/devoidc ./hack/devoidc

FROM gcr.io/distroless/static:nonroot AS devoidc
COPY --from=build-devoidc /out/devoidc /devoidc
USER 65532:65532
ENTRYPOINT ["/devoidc"]

FROM gcr.io/distroless/static:nonroot AS controlplane
COPY --from=build-controlplane /out/controlplane /controlplane
USER 65532:65532
ENTRYPOINT ["/controlplane"]

FROM gcr.io/distroless/static:nonroot AS dataplane
COPY --from=build-dataplane /out/dataplane /dataplane
USER 65532:65532
ENTRYPOINT ["/dataplane"]

FROM gcr.io/distroless/static:nonroot AS operator
COPY --from=build-operator /out/operator /operator
USER 65532:65532
ENTRYPOINT ["/operator"]
