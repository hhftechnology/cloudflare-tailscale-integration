# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM node:24.22.1-bookworm-slim@sha256:be8204d4bd327363357f532187b752ff62759c31bedf98e9e18fc08c9cbd605c AS ui-deps
WORKDIR /src/web
ENV PNPM_HOME=/pnpm COREPACK_ENABLE_DOWNLOAD_PROMPT=0
COPY web/package.json web/pnpm-lock.yaml ./
RUN --mount=type=cache,id=cti-pnpm,target=/pnpm/store corepack pnpm install --frozen-lockfile --store-dir /pnpm/store

FROM ui-deps AS ui
COPY web/ ./
RUN corepack pnpm run build

FROM --platform=$BUILDPLATFORM golang:1.27.5-bookworm@sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f AS go-deps
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download && go mod verify

FROM go-deps AS source
COPY internal/ internal/
COPY cmd/ cmd/
ENV CGO_ENABLED=0

FROM source AS build-manager
ARG TARGETARCH
COPY --from=ui /src/web/dist/ cmd/manager/public/
RUN --mount=type=cache,target=/root/.cache/go-build GOARCH=$TARGETARCH go build -mod=readonly -trimpath -ldflags="-s -w" -o /out/manager ./cmd/manager

FROM source AS build-agent
ARG TARGETARCH
RUN --mount=type=cache,target=/root/.cache/go-build GOARCH=$TARGETARCH go build -mod=readonly -trimpath -ldflags="-s -w" -o /out/agent ./cmd/agent

FROM source AS build-worker
ARG TARGETARCH
RUN --mount=type=cache,target=/root/.cache/go-build GOARCH=$TARGETARCH go build -mod=readonly -trimpath -ldflags="-s -w" -o /out/worker ./cmd/worker

FROM tailscale/tailscale:v1.106.5@sha256:9119cc18a8d35d208f30dab95072c4311516c05f2419bc58b6f380008d10b387 AS worker
RUN adduser -D -u 1000 -h /home/cti -s /bin/sh cti
COPY --from=build-worker /out/worker /worker
ENV HOME=/tmp
USER 0:0
ENTRYPOINT ["/worker"]

FROM --platform=$BUILDPLATFORM alpine:3.23@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2 AS layout
RUN mkdir -p /data /run/cti /run/control && chown -R 65532:65532 /data /run/cti /run/control

FROM cloudflare/cloudflared:2026.12.0@sha256:cfe98613e211b393c5dd7dfd7adc4d302a16d87d7601b5f193edf343cc1e0254 AS cloudflared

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
