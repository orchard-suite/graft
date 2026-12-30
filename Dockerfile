# Graft's two bases (ORC-0075), from one file.
#
# `runtime` is the lean base: the graft binary, Claude Code (the agents'
# engine, GRF-4001), release-damnit with the ssh-keygen that signs its
# landing proofs, a browser, and document tools, and no language
# toolchain. Business work starts here: a seat in Sprout, the journal,
# triage. It is published as ghcr.io/orchard-suite/graft-runtime.
#
# `engineering` builds on runtime and adds the toolchains the repositories
# Graft works in build and test with (Go, .NET, Python with uv, Rust, Bun),
# kubectl, and the Azure command line.
# Every builder starts here. It is published as ghcr.io/orchard-suite/graft,
# and the release builds it on the runtime image it just published, by
# digest (RUNTIME), so its base layers are that image's.
#
# Either image serves three containers: `graft engine serve` (the engine
# the agents run in, which runs Claude Code for each prompt), `graft
# workspace` (where the gate runs), and `graft` (the ports and the
# workers). The engine's container also runs `graft tool` and `graft
# evidence`, the agent's handle, and `graft report`, from the same binary.
# The workspace reads the files a person sends with poppler (a PDF's text,
# and its pages drawn as pictures) and tesseract (the words in every
# picture), inside the sandbox.
#
# Every package cache is under /cache: npm's and pip's in runtime, and in
# engineering NuGet's packages, Playwright's browsers for a repository's
# own Playwright, Go's modules and builds, uv's and Bun's, and Cargo's
# crates with sccache's compiled crates. A deployment
# mounts one volume there, in the engine and the workspace alike, and keeps
# it across sandboxes so each request starts warm.
#
# Every version here is pinned. Bump deliberately.

# The image engineering builds on: the runtime stage below, or the runtime
# image the release published, by digest.
ARG RUNTIME=runtime

FROM golang:1.27-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN VERSION=$(sed -E 's/ .*//' VERSION) \
 && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/graft ./cmd/graft

FROM ubuntu:24.04 AS runtime
ARG NODE_VERSION=24.22.0
ARG CLAUDE_CODE_VERSION=2.1.358
ARG RELEASE_DAMNIT_VERSION=1.14.0
ARG PLAYWRIGHT_VERSION=1.65.1
ARG PYTHON_PPTX_VERSION=1.0.2

ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates curl git bash make jq unzip xz-utils zstd tini \
      python3 python3-pip python3-docx python3-openpyxl pandoc \
      poppler-utils tesseract-ocr openssh-client \
 && rm -rf /var/lib/apt/lists/* \
 && pip3 install --no-cache-dir --break-system-packages "python-pptx==${PYTHON_PPTX_VERSION}"

# Node, which Claude Code and Playwright run on.
RUN curl -fsSL "https://nodejs.org/dist/v${NODE_VERSION}/node-v${NODE_VERSION}-linux-x64.tar.xz" | tar -C /usr/local --strip-components=1 -xJ

# A browser, Chromium with the system libraries it needs, driven by
# Playwright's command line and library, for an agent that reads the web
# or takes a picture of a page.
ENV PLAYWRIGHT_BROWSERS_PATH=/opt/ms-playwright
RUN npm install -g "playwright@${PLAYWRIGHT_VERSION}" \
 && playwright install --with-deps chromium \
 && rm -rf /var/lib/apt/lists/* /root/.npm

# release-damnit: the commit-msg hook, the gate's commit check, and landing,
# for the repositories that version with it. Its landing proof is signed
# with ssh-keygen, from openssh-client above.
RUN curl -fsSL "https://github.com/dsswift/release-damnit/releases/download/v${RELEASE_DAMNIT_VERSION}/release-damnit-linux-amd64" \
      -o /usr/local/bin/release-damnit \
 && chmod +x /usr/local/bin/release-damnit

# Claude Code, the agents' engine. It reaches the model only through
# Graft's gate (ANTHROPIC_BASE_URL). It hangs on any prompt under a bare
# virtual CPU model, such as kvm64; a host CPU model runs it.
RUN npm install -g "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}" && npm cache clean --force

ENV npm_config_cache=/cache/npm \
    PIP_CACHE_DIR=/cache/pip
RUN mkdir -p /cache /data /work && chown 1000:1000 /cache /data /work

COPY --from=build /out/graft /usr/local/bin/graft

# uid 1000 is the base image's `ubuntu` user.
USER 1000:1000
ENV HOME=/home/ubuntu \
    GRAFT_DATA_DIR=/data \
    GRAFT_WORK_DIR=/work
ENTRYPOINT ["/usr/bin/tini", "--"]
CMD ["graft"]

FROM ${RUNTIME} AS engineering
ARG GO_VERSION=1.27.2
ARG DOTNET_SDK_VERSION=10.0.402
ARG RUST_VERSION=1.97.1
ARG UV_VERSION=0.13.5
ARG BUN_VERSION=1.4.4
ARG SCCACHE_VERSION=0.21.0
ARG KUBECTL_VERSION=1.37.4
ARG KUBECTL_SHA256=dbb78632a3ce9f64c5dbe98bf4200d3063ef67f806745cdf95caf0e1497f4ca8
ARG AZURE_CLI_VERSION=2.94.1
ARG MICROSOFT_KEY_SHA256=2fa9c05d591a1582a9aba276272478c262e95ad00acf60eaee1644d93941e3c6

USER root
RUN apt-get update && apt-get install -y --no-install-recommends \
      build-essential pkg-config libicu74 python3-venv \
 && rm -rf /var/lib/apt/lists/*

# Go
RUN curl -fsSL "https://go.dev/dl/go${GO_VERSION}.linux-amd64.tar.gz" | tar -C /usr/local -xz
ENV PATH="/usr/local/go/bin:${PATH}"

# .NET SDK
RUN curl -fsSL https://dot.net/v1/dotnet-install.sh -o /tmp/dotnet-install.sh \
 && bash /tmp/dotnet-install.sh --version "${DOTNET_SDK_VERSION}" --install-dir /usr/local/dotnet \
 && rm /tmp/dotnet-install.sh
ENV PATH="/usr/local/dotnet:${PATH}" DOTNET_CLI_TELEMETRY_OPTOUT=1 DOTNET_NOLOGO=1 DOTNET_SKIP_FIRST_TIME_EXPERIENCE=1

# Rust. The toolchain and its commands are read-only, at /usr/local/rustup
# and /usr/local/cargo/bin; Cargo's home, where it keeps the crates it
# fetches, is in the cache below. sccache keeps compiled crates there too.
# A debug build keeps its debug info beside the objects, as on a Mac, so
# the linker never copies it into the program.
ENV RUSTUP_HOME=/usr/local/rustup
ENV PATH="/usr/local/cargo/bin:${PATH}"
RUN HOME=/root CARGO_HOME=/usr/local/cargo sh -c 'curl -fsSL https://sh.rustup.rs | sh -s -- -y --no-modify-path --profile minimal \
      --default-toolchain "${RUST_VERSION}" --component rustfmt,clippy' \
 && rustc --version
RUN curl -fsSL "https://github.com/mozilla/sccache/releases/download/v${SCCACHE_VERSION}/sccache-v${SCCACHE_VERSION}-x86_64-unknown-linux-musl.tar.gz" \
    | tar -C /usr/local/bin --strip-components=1 -xz "sccache-v${SCCACHE_VERSION}-x86_64-unknown-linux-musl/sccache" \
 && sccache --version

# uv, the Python project manager some repositories use.
RUN curl -fsSL "https://github.com/astral-sh/uv/releases/download/${UV_VERSION}/uv-x86_64-unknown-linux-gnu.tar.gz" \
    | tar -C /usr/local/bin --strip-components=1 -xz uv-x86_64-unknown-linux-gnu/uv uv-x86_64-unknown-linux-gnu/uvx

# Bun, the runtime and package manager some repositories build and test with.
RUN curl -fsSL "https://github.com/oven-sh/bun/releases/download/bun-v${BUN_VERSION}/bun-linux-x64.zip" -o /tmp/bun.zip \
 && unzip -j /tmp/bun.zip bun-linux-x64/bun -d /usr/local/bin \
 && rm /tmp/bun.zip \
 && ln -s /usr/local/bin/bun /usr/local/bin/bunx \
 && bun --version

# kubectl, for a conversation whose template serves a cluster: its
# kubeconfig points each context at the gate, which lends the call the
# person's own pass, so the sandbox holds no cluster credential.
RUN curl -fsSL "https://dl.k8s.io/release/v${KUBECTL_VERSION}/bin/linux/amd64/kubectl" -o /usr/local/bin/kubectl \
 && echo "${KUBECTL_SHA256}  /usr/local/bin/kubectl" | sha256sum -c - \
 && chmod +x /usr/local/bin/kubectl \
 && kubectl version --client

# The Azure command line, for a conversation whose template serves a
# cloud: its calls to the cloud's own hosts are carried to the gate, and its
# managed identity is the gate's stand-in, so the sandbox holds no Azure
# credential.
RUN curl -fsSL https://packages.microsoft.com/keys/microsoft.asc -o /tmp/microsoft.asc \
 && echo "${MICROSOFT_KEY_SHA256}  /tmp/microsoft.asc" | sha256sum -c - \
 && apt-get update && apt-get install -y --no-install-recommends gnupg \
 && gpg --dearmor -o /usr/share/keyrings/microsoft.gpg /tmp/microsoft.asc \
 && rm /tmp/microsoft.asc \
 && echo "deb [arch=amd64 signed-by=/usr/share/keyrings/microsoft.gpg] https://packages.microsoft.com/repos/azure-cli/ noble main" > /etc/apt/sources.list.d/azure-cli.list \
 && apt-get update && apt-get install -y --no-install-recommends "azure-cli=${AZURE_CLI_VERSION}-1~noble" \
 && rm -rf /var/lib/apt/lists/* \
 && az version --output none
# az as a conversation runs it: its calls to each host the gate serves are
# carried to the gate.
COPY --chmod=0755 scripts/az /usr/local/bin/az

# A repository's own Playwright installs the browser it wants into the
# cache, at run time.
ENV PLAYWRIGHT_BROWSERS_PATH=/cache/ms-playwright \
    NUGET_PACKAGES=/cache/nuget/packages \
    NUGET_HTTP_CACHE_PATH=/cache/nuget/http \
    GOMODCACHE=/cache/go/mod \
    GOCACHE=/cache/go/build \
    UV_CACHE_DIR=/cache/uv \
    BUN_INSTALL_CACHE_DIR=/cache/bun \
    CARGO_HOME=/cache/cargo \
    RUSTC_WRAPPER=sccache \
    CARGO_PROFILE_DEV_SPLIT_DEBUGINFO=unpacked \
    SCCACHE_DIR=/cache/sccache \
    SCCACHE_CACHE_SIZE=20G

USER 1000:1000
