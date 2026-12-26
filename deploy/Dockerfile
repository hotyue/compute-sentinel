# compute-sentinel 服务端镜像
# 构建上下文必须是仓库根目录：docker build -f deploy/Dockerfile .
FROM golang:1.27-alpine AS build
WORKDIR /src
# 国内构建走 goproxy.cn，避免 proxy.golang.org 超时
ENV GOPROXY=https://goproxy.cn,direct
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/cs-server ./cmd/server

FROM alpine:3.22
RUN apk add --no-cache ca-certificates && adduser -D -H cs
USER cs
COPY --from=build /out/cs-server /usr/local/bin/cs-server
COPY --from=build /src/web /web
ENV CS_LISTEN=0.0.0.0:18080 \
    CS_DATA_DIR=/data \
    CS_WEB_DIR=/web
VOLUME /data
EXPOSE 18080
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s \
  CMD wget -qO- http://127.0.0.1:18080/healthz >/dev/null 2>&1 || exit 1
ENTRYPOINT ["cs-server"]
