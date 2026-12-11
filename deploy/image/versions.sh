# shellcheck shell=sh disable=SC2034 # read by sandbox-image.sh, provision.sh and check.sh
# Every pinned version of the sandbox base image, one place: a bump edits only this file (the few unpinned tools
# are named below). Per architecture
# (Debian's names: amd64, arm64) the SHA-256 of each download; the upstream publishes it unless noted.
# Sourced on the host, in the builder and in every sandbox (/usr/local/share/flow/versions.sh).

# Base system: Incus' Debian 13 image (systemd), refreshed upstream daily.
SOURCE_IMAGE=images:debian/13

# Go: go.dev/dl/?mode=json.
GO_VERSION=1.27.5
GO_SHA256_amd64=174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91
GO_SHA256_arm64=6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb

# Node: nodejs.org/dist/v<version>/SHASUMS256.txt (Node calls amd64 x64).
NODE_VERSION=26.15.0
NODE_SHA256_amd64=8cca2e7a67e8e7d21ba7929638b18c5ad1c77a3229c1105b687dd1522b7c3fc6
NODE_SHA256_arm64=9e5b85bcf94d014fa1790a3215f9d72974ad5832fa9f9b9459fa01d415fd30af

# npm, its own pin, installed over the one Node bundles. SHA-256 of registry.npmjs.org/npm/-/npm-<version>.tgz,
# computed from the download: the registry publishes only sha512 (dist.integrity). A Node whose bundled npm is
# newer than NPM_VERSION fails the build.
NPM_VERSION=12.2.3
NPM_SHA256=fa0711dd513fa1386bbad3962a292cb813461cb57dedf07d6eb7efe76dffe897

# Claude Code CLI, the native build: its release bucket's <version>/manifest.json. The version the sidecar's
# Claude Agent SDK names as claudeCodeVersion (sidecar/package-lock.json, the SDK's package.json);
# sidecar/src/pins.test.ts fails when the two differ.
CLAUDE_VERSION=2.1.341
CLAUDE_SHA256_amd64=7ed575937424744e244f16560d71438c1f4e77f3d1487b24d153d2750eb4baaa
CLAUDE_SHA256_arm64=b406fb810df10643416b6699bcab0c64a4bb6c7a766b5c09a591ae0f7d3f6b91

# OpenCode v2: GitHub releases of anomalyco/opencode, SHA256SUMS (v2 is not on npm, whose latest is 1.x).
OPENCODE_VERSION=2.5.1
OPENCODE_SHA256_amd64=44fb9fb3de611c98ea42a1f5b5fc016952044f69afafd392b86f867b64291def
OPENCODE_SHA256_arm64=6afc1b953127381518082622e338aec53d4f11f4840d99c3123e3b8845f23372

# No pin: gh, shellcheck, uv and yq come as their latest GitHub release at build time (provision.sh latest), checked
# against GitHub's asset digest, their versions in the inventory. Standalone tools nothing in Flow depends on: a
# bump commit each would buy nothing. The digest comes from the same place as the file, so it catches a broken
# download, not a compromised release.
# ShellCheck at least SHELLCHECK_MIN: Debian 13's 0.10.0 fails riptide's scripts (SC2317) where 0.11.0 passes
# (spike 10).
SHELLCHECK_MIN=0.11.0

# Playwright, installed globally from npm (npm checks the registry's integrity), with its Chromium and WebKit
# builds and their system dependencies (playwright install --with-deps).
PLAYWRIGHT_VERSION=1.66.0

# Docker Engine from Docker's apt repository for trixie. The repository's signing key, checked by its SHA-256
# (fingerprint 9DC8 5822 9FC7 DD38 854A E2D8 8D81 803C 0EBF CD88, checked once with gpg; Docker publishes the
# fingerprint, not a file hash); apt checks the packages against it. docker-ce-rootless-extras (dockerd-rootless.sh,
# rootlesskit) comes at DOCKER_APT_VERSION, like docker-ce and docker-ce-cli.
DOCKER_KEY_SHA256=1500c1f56fa9e26b9b8f42452a553675796ade0807cdce11975eb98170b3a570
DOCKER_VERSION=29.10.1
DOCKER_APT_VERSION=5:29.10.1-1~debian.13~trixie
CONTAINERD_APT_VERSION=2.4.2-4~debian.13~trixie
BUILDX_APT_VERSION=0.39.1-1~debian.13~trixie
COMPOSE_APT_VERSION=5.8.0-1~debian.13~trixie

# From Debian 13 itself (signed by Debian, versions as the point release has them; listed in the inventory):
# git, make, gcc, libc6-dev, curl, jq, python3, ripgrep, unzip, zip, xz-utils, openssh-client, sqlite3,
# postgresql-client (17), universal-ctags, ffmpeg, imagemagick, librsvg2-bin, poppler-utils (pdftoppm: Claude
# Code's Read renders PDFs with it; pdftotext), pandoc (docx, odt, epub, rtf, html as text), python3-venv and
# python3-pip (venvs; Debian's python3 has no ensurepip), g++ and pkgconf (node-gyp, cgo), git-lfs, wget, rsync,
# patch, tree, bind9-dnsutils (dig), netcat-openbsd (nc), lsof, strace, gnupg. Real package names only: the
# inventory's dpkg-query refuses a virtual one (dnsutils) and fails the build. Rootless Docker's own: uidmap
# (newuidmap, newgidmap), slirp4netns (the daemon's network), dbus-user-session (the agent's systemd user manager).
DEBIAN_PACKAGES="ca-certificates curl git make gcc libc6-dev jq python3 ripgrep unzip zip xz-utils openssh-client
sqlite3 postgresql-client universal-ctags ffmpeg imagemagick librsvg2-bin procps less file iproute2 iputils-ping
poppler-utils pandoc python3-venv python3-pip g++ pkgconf git-lfs wget rsync patch tree bind9-dnsutils
netcat-openbsd lsof strace gnupg uidmap slirp4netns dbus-user-session"
