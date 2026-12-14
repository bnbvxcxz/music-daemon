FROM golang:alpine AS builder
ENV GOTOOLCHAIN=auto
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
ARG GIT_COMMIT=unknown
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${VERSION} -X main.gitCommit=${GIT_COMMIT}" -o /out/music-daemon ./cmd/music-daemon

FROM alpine:3.21
ARG TARGETARCH
RUN apk add --no-cache ca-certificates chromaprint ffmpeg tzdata \
    && case "${TARGETARCH:-$(uname -m)}" in \
         arm64|aarch64) ytdlp_asset="yt-dlp_musllinux_aarch64" ;; \
         *) ytdlp_asset="yt-dlp_musllinux" ;; \
       esac \
    && wget -qO /usr/local/bin/yt-dlp "https://github.com/yt-dlp/yt-dlp/releases/latest/download/${ytdlp_asset}" \
    && chmod 0755 /usr/local/bin/yt-dlp \
    && adduser -D -u 1000 -h /app musicdaemon \
    && mkdir -p /music /staging /downloads \
    && chown 1000:1000 /music /staging /downloads
COPY --from=builder /out/music-daemon /usr/local/bin/music-daemon
USER 1000:1000
EXPOSE 8080
HEALTHCHECK --interval=15s --timeout=5s --start-period=10s --retries=5 \
    CMD wget -qO- http://127.0.0.1:8080/healthz >/dev/null || exit 1
ENTRYPOINT ["music-daemon"]
