# syntax=docker/dockerfile:1

FROM golang:1.27-alpine AS build
ARG GOPROXY=https://goproxy.cn,direct
ARG VERSION=dev
ENV CGO_ENABLED=0 GOPROXY=${GOPROXY}
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/q2tcas .

FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata
ENV DATA_DIR=/data \
    PORT=8023 \
    TZ=Asia/Shanghai
COPY --from=build /out/q2tcas /usr/local/bin/q2tcas
RUN mkdir -p /data
VOLUME ["/data"]
EXPOSE 8023
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD wget -qO- http://127.0.0.1:${PORT}/healthz || exit 1
ENTRYPOINT ["/usr/local/bin/q2tcas"]
