# syntax=docker/dockerfile:1

# Build:   docker build -t temotes --build-arg VERSION=v2.0.0 --build-arg REVISION=$(git rev-parse HEAD) .
# Run:     docker run --rm -p 5000:5000 --env-file .env temotes
#
# The builder always runs on the build host's architecture and cross-compiles
# for TARGETOS/TARGETARCH, so multi-arch builds never run under emulation.

ARG GO_VERSION=1.26

FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-alpine AS build
WORKDIR /src

# Dependencies first, so source edits do not invalidate the module layer.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=bind,source=go.mod,target=go.mod \
    --mount=type=bind,source=go.sum,target=go.sum \
    go mod download -x

ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
ARG REVISION=

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=bind,target=. \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath \
      -ldflags "-s -w -X main.version=${VERSION} -X main.revision=${REVISION}" \
      -o /out/temotes ./cmd/temotes

# distroless/static: CA certificates, tzdata and /etc/passwd only. No shell,
# no package manager, no curl/wget: use `temotes healthcheck` for probes.
FROM gcr.io/distroless/static-debian12:nonroot

ARG VERSION=dev
ARG REVISION=
LABEL org.opencontainers.image.title="temotes" \
      org.opencontainers.image.description="HTTP API aggregating Twitch chat emotes from Twitch, 7TV, BetterTTV and FrankerFaceZ" \
      org.opencontainers.image.source="https://github.com/adiq/temotes" \
      org.opencontainers.image.url="https://github.com/adiq/temotes" \
      org.opencontainers.image.documentation="https://adiq.github.io/temotes/" \
      org.opencontainers.image.licenses="AGPL-3.0-or-later" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${REVISION}"

COPY --from=build /out/temotes /temotes

USER nonroot:nonroot
EXPOSE 5000
HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
    CMD ["/temotes", "healthcheck"]
ENTRYPOINT ["/temotes"]
