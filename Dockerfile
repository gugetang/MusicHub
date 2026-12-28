FROM golang:1.23-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /musichub .

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates tzdata && rm -rf /var/lib/apt/lists/*
COPY --from=build /musichub /usr/local/bin/musichub
ENV PORT=9528 DATA_DIR=/data MUSIC_DIR=/music
VOLUME ["/data", "/music"]
EXPOSE 9528
ENTRYPOINT ["/usr/local/bin/musichub"]
