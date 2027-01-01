# Build Stage
FROM golang:1.25-alpine AS builder

WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY . .
# -p 8 pins the compiler to 8 build jobs, matching this machine's core count.
# Left unset, go build defaults to nproc and saturates every core, which reads
# as a runaway Docker process in any system monitor even though no container is
# involved — BuildKit runs inside dockerd.
RUN CGO_ENABLED=0 GOOS=linux go build -p 8 -ldflags="-s -w" -o /app/tomoshibi-api ./cmd/api
RUN CGO_ENABLED=0 GOOS=linux go build -p 8 -ldflags="-s -w" -o /app/tomoshibi-worker ./cmd/worker

# Obscura's upstream stealth build is glibc-linked; Alpine's gcompat lacks
# mallopt/__res_init, so stage the minimal glibc runtime beside it.
FROM debian:bookworm-slim AS glibc
RUN mkdir -p /glibc/lib && \
    cp -L /lib/x86_64-linux-gnu/libc.so.6 \
          /lib/x86_64-linux-gnu/libm.so.6 \
          /lib/x86_64-linux-gnu/libpthread.so.0 \
          /lib/x86_64-linux-gnu/libdl.so.2 \
          /lib/x86_64-linux-gnu/libresolv.so.2 \
          /lib/x86_64-linux-gnu/libstdc++.so.6 \
          /lib/x86_64-linux-gnu/libgcc_s.so.1 \
          /lib/x86_64-linux-gnu/ld-linux-x86-64.so.2 \
          /glibc/lib/

# Final Stage
FROM alpine:3.20

ARG ENGINE_VERSION=0.3.0

# Install Chromium, fonts, runtime dependencies, and tini for zombie reaping.
# apk is retried: the alpine CDN (dl-cdn.alpinelinux.org) intermittently
# SERVFAILs under load, and a single failed fetch would otherwise fail the
# whole image build. Each attempt that succeeds exits 0; only after all
# attempts fail does the build fail.
RUN apk update && \
    for i in 1 2 3 4 5; do \
        apk add --no-cache \
            chromium \
            nss \
            freetype \
            harfbuzz \
            ca-certificates \
            tzdata \
            ttf-freefont \
            font-noto-emoji \
            wqy-zenhei \
            tini && exit 0; \
        echo "apk add failed (attempt $i); retrying in 5s..."; \
        sleep 5; \
    done; \
    exit 1

# Obscura stealth build lets Fly spawn-child mode work without launching Chromium;
# Chromium stays on disk at no RAM cost. Dropping it via build arg is follow-up.
RUN apk add --no-cache curl tar patchelf && \
    for i in 1 2 3; do \
        curl -fsSL -o /tmp/obscura.tar.gz "https://github.com/h4ckf0r0day/obscura/releases/download/v${ENGINE_VERSION}/obscura-x86_64-linux-stealth.tar.gz" && \
        tar xzf /tmp/obscura.tar.gz -C /usr/local/bin/ obscura obscura-worker && \
        patchelf --set-rpath /glibc/lib /usr/local/bin/obscura /usr/local/bin/obscura-worker && \
        chmod +x /usr/local/bin/obscura /usr/local/bin/obscura-worker && \
        rm -f /tmp/obscura.tar.gz && exit 0; \
        echo "obscura download failed (attempt $i); retrying in 5s..."; \
        sleep 5; \
    done; \
    exit 1
COPY --from=glibc /glibc/lib /glibc/lib
RUN mkdir -p /lib64 && ln -sf /glibc/lib/ld-linux-x86-64.so.2 /lib64/ld-linux-x86-64.so.2

# Set env for Chromedp to find chromium
ENV CHROME_BIN=/usr/bin/chromium-browser
ENV CHROME_PATH=/usr/lib/chromium/
ENV DYNAMIC_BIN=/usr/local/bin/obscura

WORKDIR /app
COPY --from=builder /app/tomoshibi-api .
COPY --from=builder /app/tomoshibi-worker .
COPY --from=builder /app/internal/api/docs ./internal/api/docs

# Create a symlink for chromedp compatibility
RUN ln -sf /usr/bin/chromium-browser /usr/bin/google-chrome-stable

EXPOSE 7431

# tini reaps zombie processes that Chrome spawns
ENTRYPOINT ["/sbin/tini", "--"]
CMD ["./tomoshibi-api"]
