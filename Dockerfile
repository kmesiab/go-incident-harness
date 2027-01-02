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

# Optional Ghidra workstation for the reverse-engineer persona.
# docker build --target ghidra -t incident-worker:ghidra .
# Ghidra 12.2 requires JDK 25. The public zip and Temurin tarball are pinned
# by SHA-256. The harness treats analyzeHeadless as an ordinary CLI tool.
FROM base AS ghidra
USER root
RUN test "$(dpkg --print-architecture)" = amd64 \
    && apt-get update \
    && apt-get install -y --no-install-recommends unzip file binutils \
    && rm -rf /var/lib/apt/lists/*
ARG GHIDRA_VERSION=12.2
ARG GHIDRA_ZIP=ghidra_12.2_PUBLIC_20261016.zip
ARG GHIDRA_SHA256=2c2cd776db3c1f6a097ba418922378ac3649cadd5e844a6f5f088ae628a7be67
ARG GHIDRA_URL=https://github.com/NationalSecurityAgency/ghidra/releases/download/Ghidra_12.2_build/ghidra_12.2_PUBLIC_20261016.zip
ARG JDK_TGZ=OpenJDK25U-jdk_x64_linux_hotspot_25.0.5.1_2.tar.gz
ARG JDK_SHA256=760f91b22c3efc9bd1b64ff950598231be82928cc807e30691a0e7a2995a62c0
ARG JDK_URL=https://github.com/adoptium/temurin25-binaries/releases/download/jdk-25.0.5.1%2B2/OpenJDK25U-jdk_x64_linux_hotspot_25.0.5.1_2.tar.gz
RUN curl -fsSL --retry 3 "$JDK_URL" -o /tmp/jdk.tgz \
    && echo "$JDK_SHA256  /tmp/jdk.tgz" | sha256sum -c - \
    && mkdir -p /opt/jdk \
    && tar -xzf /tmp/jdk.tgz -C /opt/jdk --strip-components=1 \
    && rm /tmp/jdk.tgz \
    && curl -fsSL --retry 3 "$GHIDRA_URL" -o /tmp/ghidra.zip \
    && echo "$GHIDRA_SHA256  /tmp/ghidra.zip" | sha256sum -c - \
    && unzip -q /tmp/ghidra.zip -d /opt \
    && mv /opt/ghidra_${GHIDRA_VERSION}_PUBLIC /opt/ghidra \
    && rm /tmp/ghidra.zip \
    && test -x /opt/ghidra/support/analyzeHeadless \
    && /opt/jdk/bin/java -version
COPY worker/ghidra/NOTICE /opt/ghidra-skill/NOTICE
COPY worker/ghidra/bin/ /opt/ghidra-skill/bin/
COPY worker/ghidra/ghidra_scripts/ /opt/ghidra-skill/ghidra_scripts/
RUN chmod 0755 /opt/ghidra-skill/bin/find-ghidra /opt/ghidra-skill/bin/ghidra-analyze \
    && ln -s /opt/ghidra/support/analyzeHeadless /usr/local/bin/analyzeHeadless \
    && ln -s /opt/ghidra-skill/bin/ghidra-analyze /usr/local/bin/ghidra-analyze \
    && ln -s /opt/ghidra-skill/bin/find-ghidra /usr/local/bin/find-ghidra \
    && ln -s /opt/jdk/bin/java /usr/local/bin/java \
    && chmod -R a+rX /opt/ghidra /opt/jdk /opt/ghidra-skill \
    && for tool in analyzeHeadless ghidra-analyze find-ghidra java file objdump readelf; do command -v "$tool" || exit 1; done
ENV JAVA_HOME=/opt/jdk \
    GHIDRA_HOME=/opt/ghidra \
    GHIDRA_INSTALL_DIR=/opt/ghidra \
    PATH="/opt/jdk/bin:/opt/ghidra/support:/opt/ghidra-skill/bin:${PATH}" \
    MAXMEM=2G
USER 10001:10001

# Optional verification workstation for the bug-bounty-hunter persona.
# docker build --target bughunter -t incident-worker:bughunter .
# Compilers and sanitizers prove a candidate flaw at runtime; osv-scanner
# cross-references dependencies against the OSV/GHSA advisory record. The
# osv-scanner binary is pinned by SHA-256. The harness treats each as an
# ordinary CLI tool.
FROM base AS bughunter
USER root
RUN test "$(dpkg --print-architecture)" = amd64 \
    && apt-get update \
    && apt-get install -y --no-install-recommends \
       gcc clang make valgrind binutils file libc6-dev libasan8 libubsan1 libclang-rt-14-dev \
    && rm -rf /var/lib/apt/lists/*
ARG OSV_SCANNER_VERSION=2.8.1
ARG OSV_SCANNER_SHA256=57f5f728d1d2e5fe74c38e9e900d3ce707316b206360cfc3a798eb997d183b1f
# Bump OSV_SCANNER_VERSION and OSV_SCANNER_SHA256 together; the URL derives from the version.
ARG OSV_SCANNER_URL=https://github.com/google/osv-scanner/releases/download/v${OSV_SCANNER_VERSION}/osv-scanner_linux_amd64
RUN curl -fsSL --retry 3 "$OSV_SCANNER_URL" -o /usr/local/bin/osv-scanner \
    && echo "$OSV_SCANNER_SHA256  /usr/local/bin/osv-scanner" | sha256sum -c - \
    && chmod 0755 /usr/local/bin/osv-scanner \
    && for tool in gcc clang make valgrind osv-scanner file objdump readelf; do command -v "$tool" || exit 1; done
USER 10001:10001

# Optional Android decompile/audit workstation for the mobile-audit persona.
# docker build --target mobile -t incident-worker:mobile .
# Builds on the ghidra stage (JDK 25 + headless Ghidra for native .so libraries)
# and adds jadx (DEX -> Java) and apktool (resources, smali, AndroidManifest).
# Both archives are pinned by SHA-256. The harness treats each as an ordinary
# CLI tool. No Android SDK, emulator or device: static decompilation only.
FROM ghidra AS mobile
USER root
ARG JADX_VERSION=1.5.7
ARG JADX_SHA256=1755e4242ade71a077438723689f404079592ec7764a3a0572f98fef94ebcbf3
# Bump JADX_VERSION and JADX_SHA256 together; the URL derives from the version.
ARG JADX_URL=https://github.com/skylot/jadx/releases/download/v${JADX_VERSION}/jadx-${JADX_VERSION}.zip
ARG APKTOOL_VERSION=3.1.0
ARG APKTOOL_SHA256=3f842b204c9f4a6ace43bf6faa67edb7d2b2f816b62c64242332d87554864713
# Bump APKTOOL_VERSION and APKTOOL_SHA256 together; the URL derives from the version.
ARG APKTOOL_URL=https://github.com/iBotPeaches/Apktool/releases/download/v${APKTOOL_VERSION}/apktool_${APKTOOL_VERSION}.jar
RUN curl -fsSL --retry 3 "$JADX_URL" -o /tmp/jadx.zip \
    && echo "$JADX_SHA256  /tmp/jadx.zip" | sha256sum -c - \
    && mkdir -p /opt/jadx /opt/apktool \
    && unzip -q /tmp/jadx.zip -d /opt/jadx \
    && rm /tmp/jadx.zip \
    && curl -fsSL --retry 3 "$APKTOOL_URL" -o /opt/apktool/apktool.jar \
    && echo "$APKTOOL_SHA256  /opt/apktool/apktool.jar" | sha256sum -c - \
    && printf '#!/bin/bash\nexec java -jar /opt/apktool/apktool.jar "$@"\n' > /usr/local/bin/apktool \
    && chmod 0755 /usr/local/bin/apktool \
    && ln -s /opt/jadx/bin/jadx /usr/local/bin/jadx \
    && chmod -R a+rX /opt/jadx /opt/apktool \
    && for tool in jadx apktool java file objdump readelf analyzeHeadless; do command -v "$tool" || exit 1; done
# iOS static-analysis toolchain. ktool (PyPI k2l) parses Mach-O binaries, dumps
# Objective-C class headers, and reads the LC_ENCRYPTION_INFO load command so the
# auditor can tell an unencrypted binary from a FairPlay-encrypted App Store
# binary; plistutil converts binary Info.plist to XML. Ghidra (from the base
# stage) disassembles unencrypted Mach-O. App Store binaries are FairPlay
# encrypted and cannot be decompiled without a jailbroken device to dump them.
# Python packages are pinned by hash in requirements-ios.txt and installed with
# --require-hashes into a dedicated venv.
COPY requirements-ios.txt /tmp/requirements-ios.txt
RUN apt-get update \
    && apt-get install -y --no-install-recommends python3-pip python3-venv libplist-utils \
    && rm -rf /var/lib/apt/lists/* \
    && python3 -m venv /opt/ktool \
    && /opt/ktool/bin/pip install --no-cache-dir --require-hashes -r /tmp/requirements-ios.txt \
    && ln -s /opt/ktool/bin/ktool /usr/local/bin/ktool \
    && rm /tmp/requirements-ios.txt \
    && for tool in ktool plistutil; do command -v "$tool" || exit 1; done
USER 10001:10001


# Keep the default build lean and portable for isolated diagnostics/CI.
FROM base AS minimal
