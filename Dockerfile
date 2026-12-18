# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM node:24.22.1-bookworm-slim@sha256:be8204d4bd327363357f532187b752ff62759c31bedf98e9e18fc08c9cbd605c AS ui-deps
WORKDIR /src/web
ENV PNPM_HOME=/pnpm COREPACK_ENABLE_DOWNLOAD_PROMPT=0
COPY web/package.json web/pnpm-lock.yaml ./
RUN --mount=type=cache,id=cti-pnpm,target=/pnpm/store corepack pnpm install --frozen-lockfile --store-dir /pnpm/store

FROM ui-deps AS ui
COPY web/ ./
ARG CTI_VERSION
RUN VITE_CTI_VERSION="$CTI_VERSION" corepack pnpm run build

FROM --platform=$BUILDPLATFORM golang:1.27.5-bookworm@sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f AS toolchain
ENV GOTOOLCHAIN=local CGO_ENABLED=0

FROM toolchain AS go-deps
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download && go mod verify

FROM go-deps AS source
COPY internal/ internal/
COPY cmd/ cmd/

FROM source AS build-manager
ARG TARGETARCH
ARG CTI_VERSION=dev
ARG CTI_REVISION
COPY --from=ui /src/web/dist/ cmd/manager/public/
RUN --mount=type=cache,target=/root/.cache/go-build GOARCH=$TARGETARCH go build -mod=readonly -trimpath \
    -ldflags="-s -w -X github.com/hhftechnology/cloudflare-tailscale-integration/internal/updates.Version=$CTI_VERSION -X github.com/hhftechnology/cloudflare-tailscale-integration/internal/updates.Revision=$CTI_REVISION" -o /out/manager ./cmd/manager

FROM source AS build-agent
ARG TARGETARCH
RUN --mount=type=cache,target=/root/.cache/go-build GOARCH=$TARGETARCH go build -mod=readonly -trimpath -ldflags="-s -w" -o /out/agent ./cmd/agent

FROM source AS build-worker
ARG TARGETARCH
RUN --mount=type=cache,target=/root/.cache/go-build GOARCH=$TARGETARCH go build -mod=readonly -trimpath -ldflags="-s -w" -o /out/worker ./cmd/worker

# Build both connector releases using the same patched Go and x/net as
# the manager. Keep upstream module replacements and verify source checksums.
FROM toolchain AS cloudflared
WORKDIR /build
RUN module=github.com/cloudflare/cloudflared@v0.0.0-20261217131526-73fc76dfd2d2 && \
    go mod download -json "$module" > /tmp/module.json && \
    grep -F '"Sum": "h1:thGZtiNYO3cHuArLgXUHHot1sWSNfbk7zbH04BDFR9c="' /tmp/module.json && \
    cp -R "/go/pkg/mod/$module/." . && \
    go mod edit -require=golang.org/x/net@v0.64.0 && go mod download golang.org/x/net
ARG TARGETARCH
RUN --mount=type=cache,target=/root/.cache/go-build GOARCH=$TARGETARCH go build -mod=mod -trimpath \
    -ldflags="-s -w -X main.Version=2026.12.2-cti -X main.BuildTime=2026-12-17" \
    -o /usr/local/bin/cloudflared ./cmd/cloudflared

FROM go-deps AS tailscale
WORKDIR /build
RUN cp -R /go/pkg/mod/tailscale.com@v1.106.7/. . && \
    go mod edit -require=golang.org/x/net@v0.64.0 && go mod download golang.org/x/net
ARG TARGETARCH
RUN --mount=type=cache,target=/root/.cache/go-build GOARCH=$TARGETARCH go build -mod=mod -trimpath \
    -ldflags="-s -w -X tailscale.com/version.longStamp=1.106.7-cti -X tailscale.com/version.shortStamp=1.106.7" \
    -o /out/ ./cmd/tailscale ./cmd/tailscaled

FROM cgr.dev/chainguard/wolfi-base@sha256:a3d83c66a74e1b56efd55040a69a92e1f7b6d23176636e404379be291b7902f2 AS worker
# Wolfi pins individual packages in world. Allow security updates from its signed repository.
RUN sed -i 's/=.*//' /etc/apk/world && \
    apk upgrade --no-cache && \
    apk add --no-cache ca-certificates iptables iproute2 iputils && \
    adduser -D -u 1000 -h /home/cti -s /bin/sh cti
# Wolfi ships both backends in iptables. Keep the previous nft default for IPv4 and IPv6.
# Check links only here. Even iptables -V opens a netlink socket unsupported by QEMU.
RUN set -eu; \
    for tool in iptables ip6tables; do \
        for suffix in "" -save -restore; do \
            ln -sf "$tool-nft$suffix" "/usr/bin/$tool$suffix"; \
            test -x "/usr/bin/$tool$suffix"; \
            test -x "/usr/bin/$tool-legacy$suffix"; \
        done; \
    done
COPY --from=tailscale /out/ /usr/local/bin/
COPY --from=build-worker /out/worker /worker
ENV HOME=/tmp
USER 0:0
ENTRYPOINT ["/worker"]

FROM --platform=$BUILDPLATFORM alpine:3.23@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2 AS layout
RUN mkdir -p /data /run/cti /run/control && chown -R 65532:65532 /data /run/cti /run/control

FROM scratch AS agent
COPY --from=layout --chown=65532:65532 /data /data
COPY --from=layout --chown=65532:65532 /run/control /run/control
COPY --from=build-agent /out/agent /agent
USER 65532:65532
ENTRYPOINT ["/agent"]

FROM scratch AS manager
COPY --from=layout --chown=65532:65532 /data /data
COPY --from=layout --chown=65532:65532 /run/cti /run/cti
COPY --from=go-deps /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=cloudflared /usr/local/bin/cloudflared /usr/local/bin/cloudflared
COPY --from=build-manager /out/manager /manager
ENV CTI_RUN_DIR=/run/cti CTI_DATA_DIR=/data HOME=/data PATH=/usr/local/bin
USER 65532:65532
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s CMD ["/manager","health"]
ENTRYPOINT ["/manager"]
