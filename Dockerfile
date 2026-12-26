# syntax=docker/dockerfile:1.7
# One image, two roles: `remora server` (default) and `remora agent`.

# ---- UI ----
FROM node:22-alpine AS ui
WORKDIR /src
COPY DESIGN.md ./
COPY web/package.json web/package-lock.json ./web/
RUN cd web && npm ci --no-audit --no-fund
COPY web ./web
COPY internal/web ./internal/web
RUN cd web && npm run build

# ---- Go ----
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=ui /src/internal/web/dist ./internal/web/dist
ARG VERSION=dev
ARG COMMIT=unknown
# Pure Go (SQLite via modernc.org/sqlite): static binary, no CGO.
RUN CGO_ENABLED=0 go build -trimpath \
      -ldflags "-s -w -X github.com/heysubinoy/remora/internal/version.Version=${VERSION} -X github.com/heysubinoy/remora/internal/version.Commit=${COMMIT}" \
      -o /out/remora ./cmd/remora

# ---- runtime ----
FROM alpine:3.22
# git: the server reads pipelines from repositories.
# openssh-client: SSH repo URLs. docker-cli: agents running `image:` jobs.
RUN apk add --no-cache ca-certificates git openssh-client tini docker-cli \
 && addgroup -S remora && adduser -S -G remora -h /var/lib/remora remora \
 && mkdir -p /data && chown remora:remora /data
COPY --from=build /out/remora /usr/local/bin/remora
USER remora
ENV REMORA_DATA_DIR=/data \
    REMORA_ADDR=:8080 \
    REMORA_LOG_FORMAT=json \
    REMORA_AGENT_HOME=/var/lib/remora
VOLUME ["/data"]
EXPOSE 8080
# The same image runs agents, which serve no HTTP: only probe /readyz when
# this container is the server.
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD pgrep -f "remora [s]erver" >/dev/null || exit 0; \
      wget -qO- "http://127.0.0.1:${REMORA_ADDR##*:}/readyz" >/dev/null || exit 1
ENTRYPOINT ["/sbin/tini", "--", "remora"]
CMD ["server"]
