# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM node:22-bookworm-slim AS web-builder
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.26-bookworm AS go-builder
ARG TARGETOS=linux
ARG TARGETARCH
WORKDIR /src
COPY go.mod ./
COPY cmd/ ./cmd/
COPY internal/ ./internal/
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags="-s -w" -o /out/gpufleet ./cmd/gpufleet

FROM python:3.12-slim-bookworm

LABEL org.opencontainers.image.source="https://github.com/tengen-lab/gpufleet" \
      org.opencontainers.image.description="Multi-cloud GPU scheduling, Colab CLI keepalive, AutoDL OpenAPI & Tailscale mesh control plane" \
      org.opencontainers.image.licenses="MIT"

RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates \
      curl \
      tzdata \
    && rm -rf /var/lib/apt/lists/*

# Official google-colab-cli + file-backed keyring so OAuth credentials persist under /data in headless containers.
RUN pip install --no-cache-dir \
      google-colab-cli==0.8.1 \
      keyrings.alt==5.0.2

COPY --from=go-builder /out/gpufleet /usr/local/bin/gpufleet
COPY --from=web-builder /src/web/dist /srv/gpufleet/web
COPY docker/entrypoint.sh /usr/local/bin/docker-entrypoint.sh

RUN chmod +x /usr/local/bin/gpufleet /usr/local/bin/docker-entrypoint.sh \
    && mkdir -p /data \
    && chmod 700 /data

ENV GPUFLEET_ADDR=0.0.0.0:8090 \
    GPUFLEET_STATE_FILE=/data/state.json \
    COLAB_BIN=/usr/local/bin/colab \
    COLAB_SESSIONS_CONFIG=/data/colab/sessions.json \
    XDG_DATA_HOME=/data/xdg \
    XDG_CONFIG_HOME=/data/config \
    PYTHON_KEYRING_BACKEND=keyrings.alt.file.PlaintextKeyring

VOLUME ["/data"]
EXPOSE 8090

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD curl -fsSL http://127.0.0.1:8090/api/v1/health >/dev/null || exit 1

ENTRYPOINT ["/usr/local/bin/docker-entrypoint.sh"]
CMD ["serve", "--web-dir", "/srv/gpufleet/web"]
