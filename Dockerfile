FROM node:24.24.0-bookworm-slim@sha256:57701ab7c5e907b8a28c043c4ae5dad66156fc2016bc05602f07d688cf2c0202 AS node-runtime

# The base image manifest is pinned. APT uses Debian's signed repositories;
# security fixes can change installed package versions between builds. Pin the
# resulting image digest in deployments for an immutable workstation.
FROM debian:bookworm-slim@sha256:8fc23199a66929a35c183c2592c022cd5a99f07fd512fc0e1b9cee4b7329fe2c AS base
RUN apt-get update \
    && apt-get install -y --no-install-recommends \
       bash ca-certificates curl git gh awscli jq ripgrep python3 sqlite3 postgresql-client openssh-client \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --gid 10001 incident \
    && useradd --uid 10001 --gid 10001 --home-dir /workspace --no-create-home --shell /bin/bash incident \
    && mkdir /workspace \
    && chown 10001:10001 /workspace \
    && for tool in git gh aws psql python3 sqlite3 curl jq rg; do command -v "$tool" || exit 1; done
ENV HOME=/workspace GIT_TERMINAL_PROMPT=0
WORKDIR /workspace
USER 10001:10001
ENTRYPOINT ["/bin/bash"]

# Optional browser workstation. The harness treats upstream executables as
# ordinary CLI tools; no browser-specific lifecycle lives in the harness.
FROM base AS browser
USER root
# Build-time installation only, with a locked Microsoft MCP package and its
# matching Chromium revision. No npx or browser downloads during investigation.
COPY --from=node-runtime /usr/local/bin/node /usr/local/bin/node
COPY --from=node-runtime /usr/local/lib/node_modules/npm /usr/local/lib/node_modules/npm
RUN ln -s ../lib/node_modules/npm/bin/npm-cli.js /usr/local/bin/npm \
    && ln -s ../lib/node_modules/npm/bin/npx-cli.js /usr/local/bin/npx
COPY worker/playwright/package.json worker/playwright/package-lock.json /opt/incident-playwright/
RUN cd /opt/incident-playwright \
    && HOME=/root node /usr/local/lib/node_modules/npm/bin/npm-cli.js ci --ignore-scripts --omit=dev --no-audit --no-fund \
    && HOME=/root PLAYWRIGHT_BROWSERS_PATH=/opt/incident-playwright/browsers node node_modules/playwright/cli.js install --with-deps chromium \
    && rm -rf /root/.npm /var/lib/apt/lists/* \
    && chmod -R a+rX /opt/incident-playwright
RUN ln -s /opt/incident-playwright/node_modules/.bin/playwright /usr/local/bin/playwright \
    && ln -s /opt/incident-playwright/node_modules/.bin/playwright-mcp /usr/local/bin/playwright-mcp
ENV PLAYWRIGHT_BROWSERS_PATH=/opt/incident-playwright/browsers \
    PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1 \
    NODE_PATH=/opt/incident-playwright/node_modules
USER 10001:10001


# Opt-in x86_64 enterprise tool inventory:
# docker build --target enterprise -t incident-worker:enterprise .
# Vendor installation instructions:
# https://learn.microsoft.com/en-us/cli/azure/install-azure-cli-linux?pivots=apt
# https://developer.hashicorp.com/terraform/install
# https://www.mongodb.com/docs/v8.0/tutorial/install-mongodb-on-debian/
# Keys are retrieved over HTTPS from vendor-published URLs and scoped to
# their own repositories via signed-by; APT validates signed indexes and
# package digests. Review/approve vendor signing keys and final image digest
# in the enterprise supply-chain process; rebuild for security updates.
FROM base AS enterprise
USER root
RUN test "$(dpkg --print-architecture)" = amd64 \
    && apt-get update \
    && apt-get install -y --no-install-recommends gnupg \
    && mkdir -p /etc/apt/keyrings \
    && curl -fsSL --retry 3 https://packages.microsoft.com/keys/microsoft.asc -o /tmp/microsoft.asc \
    && curl -fsSL --retry 3 https://apt.releases.hashicorp.com/gpg -o /tmp/hashicorp.asc \
    && curl -fsSL --retry 3 https://pgp.mongodb.com/server-8.0.asc -o /tmp/mongodb.asc \
    && gpg --batch --dearmor -o /etc/apt/keyrings/microsoft.gpg /tmp/microsoft.asc \
    && gpg --batch --dearmor -o /etc/apt/keyrings/hashicorp.gpg /tmp/hashicorp.asc \
    && gpg --batch --dearmor -o /etc/apt/keyrings/mongodb.gpg /tmp/mongodb.asc \
    && chmod 0644 /etc/apt/keyrings/*.gpg \
    && printf '%s\n' 'deb [arch=amd64 signed-by=/etc/apt/keyrings/microsoft.gpg] https://packages.microsoft.com/repos/azure-cli/ bookworm main' > /etc/apt/sources.list.d/azure-cli.list \
    && printf '%s\n' 'deb [arch=amd64 signed-by=/etc/apt/keyrings/hashicorp.gpg] https://apt.releases.hashicorp.com bookworm main' > /etc/apt/sources.list.d/hashicorp.list \
    && printf '%s\n' 'deb [arch=amd64 signed-by=/etc/apt/keyrings/mongodb.gpg] https://repo.mongodb.org/apt/debian bookworm/mongodb-org/8.0 main' > /etc/apt/sources.list.d/mongodb.list \
    && printf '%s\n' 'Package: azure-cli' 'Pin: origin "packages.microsoft.com"' 'Pin-Priority: 600' '' 'Package: terraform' 'Pin: origin "apt.releases.hashicorp.com"' 'Pin-Priority: 600' '' 'Package: mongodb-mongosh' 'Pin: origin "repo.mongodb.org"' 'Pin-Priority: 600' '' 'Package: *' 'Pin: origin "packages.microsoft.com"' 'Pin-Priority: -1' '' 'Package: *' 'Pin: origin "apt.releases.hashicorp.com"' 'Pin-Priority: -1' '' 'Package: *' 'Pin: origin "repo.mongodb.org"' 'Pin-Priority: -1' > /etc/apt/preferences.d/incident-vendor \
    && apt-get update \
    && apt-get install -y --no-install-recommends azure-cli terraform mongodb-mongosh \
    && rm -rf /var/lib/apt/lists/* /tmp/*.asc \
    && for tool in az terraform mongosh; do command -v "$tool" || exit 1; done
USER 10001:10001

# Keep the default build lean and portable for isolated diagnostics/CI.
FROM base AS minimal
