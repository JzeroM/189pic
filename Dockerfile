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
ARG VERSION=dev
LABEL org.opencontainers.image.title="Quark2Tianyi CAS" \
      org.opencontainers.image.description="夸克视频同步到天翼云盘并生成 CAS 元数据" \
      org.opencontainers.image.url="https://github.com/JzeroM/189pic" \
      org.opencontainers.image.source="https://github.com/JzeroM/189pic" \
      org.opencontainers.image.licenses="AGPL-3.0" \
      org.opencontainers.image.version="${VERSION}"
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
