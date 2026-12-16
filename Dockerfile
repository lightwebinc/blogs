# syntax=docker/dockerfile:1.29.0@sha256:572cebbc2b15e6f84c077742952674889cb63cd5e9b80abdffcbe587b6f19183
#
# Two images from one build, each a single static binary on a distroless
# nonroot base:
#
#   docker build -t ghcr.io/lightwebinc/blogs .                             # the command (default)
#   docker build --target devchain -t ghcr.io/lightwebinc/blogs-devchain .  # the local chain
#
# The builder image is pinned by digest to the builder toolchain (Go
# 1.27.4), so a scan sees the standard library that ships.
#
# No ENV defaults are baked in. The overlay hosts and the facade are
# addresses of somebody's deployment and have no default anywhere: a
# default would send a producer's objects, or a reader's questions, to a
# server nobody configured. The chain view, header source and broadcaster
# default to public services on mainnet and testnet, in the image as
# anywhere else, and a regtest chain has none. Pass settings as
# BLOGS_<KEY> variables or in a config file (docs/configuration.md).
#
# The command keeps a producer's state (identity, coin pool, streams) under
# $BLOGS_HOME, ~/.blogs by default, which is /home/nonroot/.blogs here. The
# image carries that directory, empty, owned by nonroot and mode 0700, so a
# new named volume mounted there starts with the same owner and mode:
#
#   docker run --rm -v blogs-home:/home/nonroot/.blogs ghcr.io/lightwebinc/blogs init
#
# A volume mounted on a path the image lacks is created root-owned, and
# every write to it is then refused. A bind mount keeps the host
# directory's owner instead: make it writable by uid 65532, or run with
# --user.

# The builder runs on the build machine's own platform and cross-compiles
# to the target's, so an arm64 image needs no emulation.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine@sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1 AS builder
RUN apk add --no-cache git ca-certificates
WORKDIR /src

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    GOWORK=off go mod download

COPY . .
ARG VERSION=dev
# The platform BuildKit is building for. Declared without a value: a
# default here would replace BuildKit's value, and every platform's image
# would carry binaries for the default architecture.
ARG TARGETOS
ARG TARGETARCH
ARG TARGETPLATFORM
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    set -eux; \
    mkdir -p /out /state/.blogs /state/devchain; \
    for cmd in blogs devchain; do \
      GOWORK=off CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
        go build -trimpath -buildvcs=false \
          -ldflags "-s -w -X main.version=${VERSION}" \
          -o /out/$cmd ./cmd/$cmd; \
    done

# Refuse an image whose binaries are not for its platform: each one's ELF
# machine (bytes 18-19) must match TARGETPLATFORM, read apart from the
# TARGETARCH the build used.
RUN set -eu; \
    case "${TARGETPLATFORM}" in linux/amd64*) want='3e 00';; linux/arm64*) want='b7 00';; \
      *) echo "unsupported TARGETPLATFORM '${TARGETPLATFORM}'" >&2; exit 1;; esac; \
    for b in /out/*; do \
      got=$(od -An -tx1 -j18 -N2 "$b" | xargs); \
      [ "$got" = "$want" ] || { echo "$b: ELF machine '$got', want '$want' for ${TARGETPLATFORM}" >&2; exit 1; }; \
    done

# The local chain for trying blogs without a node or coin: a node's RPC and
# asset API and a header source on port 8080. It has no proof of work and
# no peers, and nothing it mines is money. Its journal, which replays the
# chain after a restart, is kept in /var/lib/devchain; mount a volume there.
FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5 AS devchain
USER nonroot:nonroot
COPY --from=builder /out/devchain /usr/local/bin/devchain
COPY --from=builder --chown=65532:65532 --chmod=0700 /state/devchain /var/lib/devchain
COPY LICENSE NOTICE LICENSE-THIRD-PARTY /usr/share/doc/blogs/
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/devchain", "-journal", "/var/lib/devchain/journal"]

# The command. Last, so a plain build produces it.
FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5 AS blogs
USER nonroot:nonroot
COPY --from=builder /out/blogs /usr/local/bin/blogs
COPY --from=builder --chown=65532:65532 --chmod=0700 /state/.blogs /home/nonroot/.blogs

# The licenses travel with the image. The binary statically contains
# go-sdk and the other modules LICENSE-THIRD-PARTY lists, whose licenses
# require their text in any copy, and static linking leaves those files
# behind.
COPY LICENSE NOTICE LICENSE-THIRD-PARTY /usr/share/doc/blogs/

# No EXPOSE: blogs listens on nothing. It is a client of overlay hosts, a
# header source and, for a producer, a node and a settlement leg.
ENTRYPOINT ["/usr/local/bin/blogs"]
