# 构建阶段固定在构建机架构上运行，再按目标平台交叉编译，
# 避免 arm64 构建走 QEMU 模拟跑 Go 编译器。
FROM --platform=$BUILDPLATFORM golang:1.26-bookworm AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" -o /musichub .

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates tzdata && rm -rf /var/lib/apt/lists/*
COPY --from=build /musichub /usr/local/bin/musichub
ENV PORT=9528 DATA_DIR=/data MUSIC_DIR=/music
VOLUME ["/data", "/music"]
EXPOSE 9528
# 注意：故意不设置 USER。现有部署的 data 卷多为 root 属主，
# 直接切非 root 会导致 SQLite 无法写入而锁死；如需非 root，
# 请先在宿主机把 data 目录属主改好，再自行加 user:。
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD ["musichub", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/musichub"]
