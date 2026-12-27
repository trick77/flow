# shellcheck shell=sh disable=SC2034 # read by sandbox-image.sh, provision.sh and check.sh
# Every pinned version of the sandbox base image, one place: a bump edits only this file (the few unpinned tools
# are named below). Per architecture
# (Debian's names: amd64, arm64) the SHA-256 of each download; the upstream publishes it unless noted.
# Sourced in the builder and in every sandbox (/usr/local/share/flow/versions.sh). The host only reads SOURCE_IMAGE
# and the versions of Go, Node, Claude Code and OpenCode (sandbox-image.sh, pin): plain NAME=value lines, set once.

# Base system: Incus' Debian 13 image (systemd), refreshed upstream daily.
SOURCE_IMAGE=images:debian/13

# Go: go.dev/dl/?mode=json.
GO_VERSION=1.27.5
GO_SHA256_amd64=174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91
GO_SHA256_arm64=6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb

# Node: nodejs.org/dist/v<version>/SHASUMS256.txt (Node calls amd64 x64).
NODE_VERSION=26.15.1
NODE_SHA256_amd64=382e7f8a496c242fcfa2063d23d7904cb5b0629a6cb059e26548f047511e41ae
NODE_SHA256_arm64=47740c479c839dec174bfffccda8207540211c4d33031759fa168472f2fa6420

# npm, its own pin, installed over the one Node bundles. SHA-256 of registry.npmjs.org/npm/-/npm-<version>.tgz,
# computed from the download: the registry publishes only sha512 (dist.integrity). A Node whose bundled npm is
# newer than NPM_VERSION fails the build.
NPM_VERSION=12.2.3
NPM_SHA256=fa0711dd513fa1386bbad3962a292cb813461cb57dedf07d6eb7efe76dffe897

# Claude Code CLI, the native build: its release bucket's <version>/manifest.json. The version the sidecar's
# Claude Agent SDK names as claudeCodeVersion (sidecar/package-lock.json, the SDK's package.json);
# sidecar/src/pins.test.ts fails when the two differ.
CLAUDE_VERSION=2.1.358
CLAUDE_SHA256_amd64=b4867406bbf4053e627d466a46dde08b509962e4f0cd240deefc08ed440617d5
CLAUDE_SHA256_arm64=8e28298e689f84b8fbe66f09ecf9acade601a50383a2bf4631bb33dd1c21c401

# OpenCode v2: GitHub releases of anomalyco/opencode, SHA256SUMS (v2 is not on npm, whose latest is 1.x).
OPENCODE_VERSION=2.6.7
OPENCODE_SHA256_amd64=528ca8f31e1260ac12e3a1898227637fec5254fd0286f0b56dbe740b8ba87217
OPENCODE_SHA256_arm64=0dfa90d9c80b232d017b6d14432306e47ed491eb9e99efdf2a8c2b4e261ee184

# No pin: gh, shellcheck, uv and yq come as their latest GitHub release at build time (provision.sh latest), checked
# against GitHub's asset digest, their versions in the inventory. Standalone tools nothing in Flow depends on: a
# bump commit each would buy nothing. The digest comes from the same place as the file, so it catches a broken
# download, not a compromised release.
# No pin either: the skills (provision.sh skill), from their repositories' default branches, so they stay current
# without anyone bumping them, as on a workstation. Nobody reviews them: whoever can push there instructs the agents.
# ShellCheck at least SHELLCHECK_MIN: Debian 13's 0.10.0 fails riptide's scripts (SC2317) where 0.11.0 passes
# (spike 10).
SHELLCHECK_MIN=0.11.0

# Playwright, installed globally from npm (npm checks the registry's integrity), with its Chromium and WebKit
# builds and their system dependencies (playwright install --with-deps), and for Python from PyPI. One pin for both,
# they share the browsers: a version PyPI lacks fails the build, so bump only to one both registries have.
PLAYWRIGHT_VERSION=1.66.1

# Docker Engine from Docker's apt repository for trixie. The repository's signing key, checked by its SHA-256
# (fingerprint 9DC8 5822 9FC7 DD38 854A E2D8 8D81 803C 0EBF CD88, checked once with gpg; Docker publishes the
# fingerprint, not a file hash); apt checks the packages against it. docker-ce-rootless-extras (dockerd-rootless.sh,
# rootlesskit) comes at DOCKER_APT_VERSION, like docker-ce and docker-ce-cli.
DOCKER_KEY_SHA256=1500c1f56fa9e26b9b8f42452a553675796ade0807cdce11975eb98170b3a570
DOCKER_VERSION=29.10.2
DOCKER_APT_VERSION=5:29.10.2-1~debian.13~trixie
CONTAINERD_APT_VERSION=2.4.3-1~debian.13~trixie
BUILDX_APT_VERSION=0.39.1-1~debian.13~trixie
COMPOSE_APT_VERSION=5.8.1-1~debian.13~trixie

# From Debian 13 itself (signed by Debian, versions as the point release has them; listed in the inventory):
# git, make, gcc, libc6-dev, curl, jq, python3, ripgrep, unzip, zip, xz-utils, openssh-client, sqlite3,
# postgresql-client (17), universal-ctags, ffmpeg, imagemagick, librsvg2-bin, poppler-utils (pdftoppm: Claude
# Code's Read renders PDFs with it; pdftotext), pandoc (docx, odt, epub, rtf, html as text), python3-venv and
# python3-pip (venvs; Debian's python3 has no ensurepip), g++ and pkgconf (node-gyp, cgo), git-lfs, wget, rsync,
# patch, tree, bind9-dnsutils (dig), netcat-openbsd (nc), lsof, strace, gnupg, bc, bzip2, zstd, bsdextrautils
# (column, hexdump), gettext-base (envsubst), uuid-runtime (uuidgen), socat, python3-yaml, python3-pil (the agent
# has no sudo; a script missing bc went on with an empty value). Real package names only: the
# inventory's dpkg-query refuses a virtual one (dnsutils) and fails the build. Rootless Docker's own: uidmap
# (newuidmap, newgidmap), slirp4netns (the daemon's network), dbus-user-session (the agent's systemd user manager).
DEBIAN_PACKAGES="ca-certificates curl git make gcc libc6-dev jq python3 ripgrep unzip zip xz-utils openssh-client
sqlite3 postgresql-client universal-ctags ffmpeg imagemagick librsvg2-bin procps less file iproute2 iputils-ping
poppler-utils pandoc python3-venv python3-pip g++ pkgconf git-lfs wget rsync patch tree bind9-dnsutils
netcat-openbsd lsof strace gnupg bc bzip2 zstd bsdextrautils gettext-base uuid-runtime socat python3-yaml
python3-pil uidmap slirp4netns dbus-user-session"
