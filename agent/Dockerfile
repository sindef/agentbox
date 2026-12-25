FROM golang:1.23-alpine AS goalctl
WORKDIR /src
COPY go.mod go.sum ./
COPY cmd/goalctl ./cmd/goalctl
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o /out/goalctl ./cmd/goalctl

FROM debian:bookworm-slim
LABEL org.opencontainers.image.source="https://github.com/sindef/agentbox"
ENV DEBIAN_FRONTEND=noninteractive
ENV TZ=UTC
ENV GOPATH=/root/go
ENV PATH=/usr/local/go/bin:/root/go/bin:/root/.opencode/bin:/usr/local/bin:/usr/bin:/bin

RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates \
    curl \
    git \
    jq \
    cron \
    tmux \
    python3 \
    python3-pip \
    python3-venv \
    gnupg \
    unzip \
    procps \
    bash \
    && rm -rf /var/lib/apt/lists/*

RUN curl -fsSL https://deb.nodesource.com/setup_22.x | bash - \
    && apt-get install -y --no-install-recommends nodejs \
    && rm -rf /var/lib/apt/lists/*

RUN ARCH=$(dpkg --print-architecture) \
    && curl -fsSL "https://go.dev/dl/go1.23.5.linux-${ARCH}.tar.gz" | tar -C /usr/local -xzf -

RUN npm install -g playwright \
    && npx playwright install --with-deps chromium \
    && rm -rf /var/lib/apt/lists/*

RUN curl -fsSL https://opencode.ai/install | bash \
    && ln -sf /root/.opencode/bin/opencode /usr/local/bin/opencode

COPY --from=goalctl /out/goalctl /usr/local/bin/goalctl
COPY agent/entrypoint.sh /usr/local/bin/agent-entrypoint
RUN chmod 0755 /usr/local/bin/agent-entrypoint /usr/local/bin/goalctl

WORKDIR /workspace
ENTRYPOINT ["/usr/local/bin/agent-entrypoint"]
