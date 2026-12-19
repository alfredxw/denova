
FROM node:22-alpine AS web
WORKDIR /src/web
RUN corepack enable && corepack prepare pnpm@11.15.1 --activate
COPY web/package.json web/pnpm-lock.yaml web/pnpm-workspace.yaml ./
COPY web/patches ./patches
RUN pnpm install --frozen-lockfile
COPY web/ ./
RUN pnpm build

FROM golang:1.27.3-alpine AS build
RUN apk add --no-cache ca-certificates git
WORKDIR /src
ENV GOPROXY=https://goproxy.cn,direct
ENV GOTOOLCHAIN=local
COPY go.mod go.sum ./
COPY agent/go.mod agent/go.sum ./agent/
RUN go mod download && cd agent && go mod download
COPY . .
COPY --from=web /src/web/dist ./internal/webfs/dist
ARG VERSION=v0.9.0
RUN CGO_ENABLED=0 go build -tags embedweb \
    -ldflags "-s -w -X denova/internal/buildinfo.Version=${VERSION}" \
    -o /out/denova ./cmd/denova/

FROM alpine:3.24.4
RUN apk add --no-cache bash ca-certificates git ripgrep tzdata
WORKDIR /app
COPY --from=build /out/denova /app/denova
COPY config.toml /app/config.toml
COPY skills /app/skills
COPY CHANGELOG.md /app/CHANGELOG.md
RUN mkdir -p /data /workspace /app/log
ENV DENOVA_DIR=/data \
    DENOVA_WORKSPACE=/workspace \
    TZ=Asia/Shanghai
EXPOSE 7789
VOLUME ["/data", "/workspace"]
HEALTHCHECK --interval=30s --timeout=5s --start-period=30s --retries=5 \
    CMD wget -q -O /dev/null http://127.0.0.1:7789/api/auth/status || exit 1
ENTRYPOINT ["/app/denova"]
CMD ["--no-open", "--port", "7789", "--workspace", "/workspace"]
