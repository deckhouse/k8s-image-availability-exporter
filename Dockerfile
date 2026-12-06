# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.27.4-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS build

WORKDIR /src

COPY go.mod go.sum ./
# Go version comes from the toolchain directive in go.mod (as in CI), the base image only bootstraps it
RUN --mount=type=cache,target=/go/pkg/mod \
    export GOTOOLCHAIN="$(sed -n 's/^toolchain //p' go.mod)" && \
    go version && go mod download

COPY . .

ARG TARGETOS
ARG TARGETARCH
ARG TAG=dev
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    export GOTOOLCHAIN="$(sed -n 's/^toolchain //p' go.mod)" && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -mod=readonly \
    -ldflags "-s -w -X github.com/flant/k8s-image-availability-exporter/pkg/version.Version=${TAG}" \
    -o /out/k8s-image-availability-exporter .

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --from=build /out/k8s-image-availability-exporter /k8s-image-availability-exporter
USER 65532:65532
ENTRYPOINT ["/k8s-image-availability-exporter"]
