# Sandbox for one AI ticket. It holds the tools an agent needs to work on a
# repository and nothing from the host: no volumes, no docker socket.
FROM debian:bookworm-slim

RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates curl git gnupg gettext-base python3 python3-pip python3-venv build-essential jq \
 && curl -fsSL https://cli.github.com/packages/githubcli-archive-keyring.gpg -o /usr/share/keyrings/githubcli.gpg \
 && echo "deb [signed-by=/usr/share/keyrings/githubcli.gpg] https://cli.github.com/packages stable main" > /etc/apt/sources.list.d/github-cli.list \
 && curl -fsSL https://deb.nodesource.com/setup_22.x | bash - \
 && apt-get install -y --no-install-recommends gh nodejs \
 && rm -rf /var/lib/apt/lists/*

ARG GO_VERSION=1.26.0
RUN curl -fsSL "https://go.dev/dl/go${GO_VERSION}.linux-amd64.tar.gz" | tar -C /usr/local -xz
ENV PATH=/usr/local/go/bin:/home/agent/go/bin:$PATH

RUN npm install -g @anthropic-ai/claude-code && npm cache clean --force

RUN useradd --create-home --uid 1000 agent && mkdir /work && chown agent:agent /work
COPY --chmod=755 entrypoint.sh /entrypoint.sh
COPY prompt.md /prompt.md

USER agent
WORKDIR /work
ENTRYPOINT ["/entrypoint.sh"]
