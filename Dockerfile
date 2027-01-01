# WebKVM — Container Image
#
# Multi-stage build:
# Stage 1: Build the Svelte SPA frontend assets
# Stage 2: Build the Go backend binary with CGO & libvirt on Ubuntu 24.04
# Stage 3: Minimal, secure runtime image based on Ubuntu 24.04

# ==============================================================================
# Stage 1: Build Frontend
# ==============================================================================
# Refresh multi-platform digests and Go checksums before each release (docs/RELEASING.md).
FROM node:22-bookworm-slim@sha256:c88745c2d38bc82ba20d2bdfdb18423b1d2b8968dbcfc6dbae140044ed14b31e AS frontend-builder

WORKDIR /src/frontend
COPY frontend/package*.json ./
RUN npm ci --prefer-offline --no-audit --ignore-scripts

COPY frontend/ ./
# VERSION is passed by docker-publish (from the git tag) so the UI version
# matches the backend baked in stage 2.
ARG VERSION=dev
RUN WEBKVM_VERSION=${VERSION} npm run build

# ==============================================================================
# Stage 2: Build Backend
# ==============================================================================
FROM ubuntu:24.04@sha256:541f4bc68ba6724c7bbf055e3f8e9fd1be134f690a5521a22e7904249ed82f09 AS backend-builder

ENV DEBIAN_FRONTEND=noninteractive

RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates \
      curl \
      build-essential \
      pkg-config \
      libvirt-dev \
    && rm -rf /var/lib/apt/lists/*

# Install Go matching host architecture (amd64 / arm64)
RUN set -eu; ARCH="$(dpkg --print-architecture)"; \
    case "$ARCH" in \
      amd64) SHA=625e6b3f7170876645a980a9c5813c1bba8b3182ba2d06f002b8dcbb599b9f1f ;; \
      arm64) SHA=f9d17b1a3568a74cf5ff519f43de64dd6b90460fb0fc875324b3df8aba991428 ;; \
      *) echo "Unsupported architecture: $ARCH" >&2; exit 1 ;; \
    esac; \
    curl -fsSL --proto '=https' --proto-redir '=https' --retry 3 "https://go.dev/dl/go1.26.12.linux-${ARCH}.tar.gz" -o /tmp/go.tgz; \
    echo "$SHA  /tmp/go.tgz" | sha256sum -c -; \
    tar -C /usr/local -xzf /tmp/go.tgz; rm /tmp/go.tgz
ENV GOTOOLCHAIN=local GOPROXY=https://proxy.golang.org
ENV PATH="/usr/local/go/bin:${PATH}"

WORKDIR /src/backend
# Cache Go dependencies layer
COPY backend/go.mod backend/go.sum ./
RUN go mod download && go mod verify
ENV GOPROXY=off

# Copy backend source
COPY backend/ ./

# Copy compiled frontend assets from Stage 1 into backend embedded FS
COPY --from=frontend-builder /src/frontend/dist ./internal/frontend/dist

ARG VERSION=dev
RUN CGO_ENABLED=1 go build -trimpath -buildvcs=false -mod=readonly -tags libvirt_dlopen -ldflags="-s -w -X main.Version=${VERSION}" -o /out/webkvm ./cmd/server && \
    CGO_ENABLED=0 go build -trimpath -buildvcs=false -mod=readonly -ldflags="-s -w -X main.Version=${VERSION}" -o /out/webkvm-cli ./cmd/cli

# ==============================================================================
# Stage 3: Minimal Runtime Image
# ==============================================================================
FROM ubuntu:24.04@sha256:541f4bc68ba6724c7bbf055e3f8e9fd1be134f690a5521a22e7904249ed82f09

# Runtime dependencies: client-side tools required for libvirt, storage,
# networking and system operations.
RUN apt-get update && apt-get upgrade -y && apt-get install -y --no-install-recommends \
      ca-certificates \
      curl \
      openssl \
      python3 \
      xorriso \
      libvirt-clients \
      qemu-utils \
      iproute2 \
      nftables \
      iptables \
      procps \
      util-linux \
      login \
      tar \
      zstd \
      xz-utils \
      systemd \
      dbus \
      gdisk \
      parted \
      e2fsprogs \
      xfsprogs \
      btrfs-progs \
      f2fs-tools \
      mdadm \
      zfsutils-linux \
      smartmontools \
    && rm -rf /var/lib/apt/lists/*

COPY --from=backend-builder /out/webkvm /usr/local/bin/webkvm
COPY --from=backend-builder /out/webkvm-cli /usr/local/bin/webkvm-cli
COPY --chmod=0755 scripts/webkvm-backup.sh /usr/local/bin/webkvm-backup.sh
COPY docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh
# Optional Incus sysext and bootstrap for the ZimaOS "+ Incus" compose variant.
# The sidecar runs /usr/share/webkvm-incus/incus-bootstrap.sh; embedding the
# asset makes first boot/offline installation independent of GitHub downloads.
COPY packaging/zimaos/validated/webkvm_incus.raw packaging/zimaos/validated/SHA256SUMS packaging/zimaos/install-incus-sysext.sh packaging/zimaos/incus-bootstrap.sh /usr/share/webkvm-incus/
RUN cd /usr/share/webkvm-incus && grep "  webkvm_incus.raw$" SHA256SUMS | sha256sum -c -
RUN chmod 0755 /usr/local/bin/webkvm /usr/local/bin/webkvm-cli /usr/local/bin/docker-entrypoint.sh \
    /usr/share/webkvm-incus/incus-bootstrap.sh /usr/share/webkvm-incus/install-incus-sysext.sh

ENV DATA_DIR=/opt/webkvm \
    BIND_ADDR=0.0.0.0 \
    PORT=8080

EXPOSE 8080

# HTTPS first (the entrypoint self-signs by default), plain HTTP fallback
# for installs with TLS disabled.
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
  CMD curl -kfsS --max-time 4 "https://127.0.0.1:${PORT:-8080}/api/health" || curl -fsS --max-time 4 "http://127.0.0.1:${PORT:-8080}/api/health" || exit 1

ENTRYPOINT ["/usr/local/bin/docker-entrypoint.sh"]
