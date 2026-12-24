# The image of test/agents/run.sh: the product's own base template, the tools that the checks need, and each coding agent
# as its publisher released it. It is built where the test runs and is never published: Claude Code is not open source,
# and its terms do not let us redistribute it.
ARG BASE
FROM docker.io/library/golang:1.27.5-bookworm AS go
FROM docker.io/library/node:24-bookworm-slim AS node24
FROM ${BASE}
USER root
RUN apt-get update \
 && apt-get install -y --no-install-recommends chromium postgresql procps ripgrep tini tmux \
 && rm -rf /var/lib/apt/lists/*
COPY --from=go /usr/local/go /usr/local/go
# The base has Node 22; the DeepSeek harness wants 24.22.3 or newer.
COPY --from=node24 /usr/local /opt/node24
ARG CLAUDE CODEX OPENCODE DSH DSH_TUI DSH_FOR_TUI
RUN npm install -g --prefix /opt/claude "@anthropic-ai/claude-code@${CLAUDE:?}"
RUN npm install -g --prefix /opt/codex "@openai/codex@${CODEX:?}"
RUN npm install -g --prefix /opt/opencode "@opencode/cli@${OPENCODE:?}"
ENV PATH=/opt/node24/bin:/usr/local/go/bin:/usr/lib/postgresql/15/bin:/opt/claude/bin:/opt/codex/bin:/opt/opencode/bin:/opt/dsh/bin:/opt/dsh-tui/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
RUN npm install -g --prefix /opt/dsh "@deepseek-ai/dsh@${DSH:?}"
# The terminal UI names the harness versions that it runs with, so it gets a harness of its own.
RUN npm install -g --prefix /opt/dsh-tui "@deepseek-ai/dsh@${DSH_FOR_TUI:?}" "@deepseek-harness-tui/dsh-tui@${DSH_TUI:?}"
RUN npm install -g --prefix /opt/dsh-tui pnpm@11
# Codex runs commands in a login shell, and Debian's /etc/profile sets PATH anew there: a tool that only the image's ENV
# names is not found.
RUN echo 'PATH=$PATH:/usr/local/go/bin' > /etc/profile.d/test-agents.sh
RUN mkdir /task && chown user:user /task
USER user
# What the terminal UI does at its first start, done here so that a session needs no registry: it installs itself as a
# profile of the harness. pnpm 11 holds back releases younger than a day; this test wants the newest one.
RUN PATH=/opt/dsh-tui/bin:$PATH PNPM_CONFIG_MINIMUM_RELEASE_AGE=0 \
    dsh plugin --profile dsh-tui add "@deepseek-harness-tui/dsh-tui@${DSH_TUI}"
COPY fakemodel.py setup.sh checks.sh tui.sh /opt/test/
COPY fixtures /opt/test/fixtures
WORKDIR /task
ENTRYPOINT []
CMD ["tini", "--", "sleep", "infinity"]
