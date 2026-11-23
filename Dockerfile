# syntax=docker/dockerfile:1

FROM golang:1.27 AS builder

ARG TARGETOS
ARG TARGETARCH

# Build info embedded into internal/build. Required: images are the real artifacts.
# `dev image` fills these in from git.
ARG VERSION
ARG COMMIT
ARG BUILD_TIME

WORKDIR /src

# Download modules first so they're cached unless go.mod/go.sum change.
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY api/ api/
COPY cmd/ cmd/
COPY internal/ internal/

RUN if [ -z "$VERSION" ] || [ -z "$COMMIT" ] || [ -z "$BUILD_TIME" ]; then \
      echo "error: VERSION, COMMIT, and BUILD_TIME build args are required (use 'dev image')" >&2; \
      exit 1; \
    fi

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} \
    go build -trimpath \
      -ldflags="-s -w \
        -X github.com/pseudomuto/tmprl-connector/internal/build.Version=${VERSION} \
        -X github.com/pseudomuto/tmprl-connector/internal/build.Commit=${COMMIT} \
        -X github.com/pseudomuto/tmprl-connector/internal/build.BuildTime=${BUILD_TIME}" \
      -o /out/operator ./cmd/operator

FROM gcr.io/distroless/static:nonroot

COPY --from=builder /out/operator /operator
USER 65532:65532

ENTRYPOINT ["/operator"]
