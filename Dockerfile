FROM golang:1.27 AS builder

WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN go generate

RUN mkdir -p /app/internal/web/static/banners
RUN mkdir -p /app/internal/web/static/mafia

RUN CGO_ENABLED=0 GOOS=linux go build -o crispy-music main.go

FROM debian:bookworm-slim

WORKDIR /app

RUN apt-get update && apt-get install -y \
    ca-certificates \
    ffmpeg \
    curl \
    wget \
    unzip \
    && rm -rf /var/lib/apt/lists/*


RUN wget -O /usr/local/bin/yt-dlp \
    https://github.com/yt-dlp/yt-dlp-nightly-builds/releases/latest/download/yt-dlp_linux \
    && chmod +x /usr/local/bin/yt-dlp

RUN curl -fsSL https://deno.land/install.sh | sh \
    && ln -sf /root/.deno/bin/deno /usr/local/bin/deno

ENV DENO_INSTALL="/root/.deno"
ENV PATH="${DENO_INSTALL}/bin:${PATH}"

COPY --from=builder /app/crispy-music .
COPY --from=builder /app/internal/web/static/banners ./internal/web/static/banners
COPY --from=builder /app/internal/web/static/mafia ./internal/web/static/mafia
COPY --from=builder /app/internal/web/static/mafia ./internal/web/static/mafia
COPY --from=builder /app/libtdjson.so.* ./

CMD ["./crispy-music"]
