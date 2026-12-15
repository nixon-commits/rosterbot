# --- build stage ---
FROM golang:1.26-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# -s -w strip the symbol table and DWARF debug info; a production container never
# debugs the binary in place, and it trims the executable by ~25%.
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /out/rosterbot .

# --- runtime stage ---
FROM debian:bookworm-slim
# awscli is gone: the S3 sync + CloudFront invalidation it performed now runs in
# the bot itself (internal/statesync), dropping ~120MB of python+awscli.
#
# chromium depends (transitively, via libgl1->mesa) on libLLVM-15.so, a 109MB
# JIT that backs mesa's llvmpipe software-GL driver. apt can't drop the mesa
# package without removing chromium, but the Fantrax chromedp login runs with
# --disable-gpu and never initialises system GL, so the shared object is never
# loaded. We delete just that .so and then prove headless chromium still renders
# DOM without it — the `grep -q` fails the build loudly if the assumption breaks.
#
# CHROMIUM_VERSION is pinned (not just "chromium" latest): on 2026-07-06
# debian-security bumped chromium to 150.0.7871.46-1~deb12u1 mid-cycle and it
# started crashing (SIGTRAP) on the CodeBuild Graviton (arm64) build host during
# this exact headless smoke test — 149.0.7827.196-1~deb12u1 had built clean days
# earlier with no Dockerfile change. Debian doesn't keep old point versions
# around once superseded, so once broken there's no unpinned way back.
#
# 2026-07-12: the 147.0.7727.137-1~deb12u1 fallback pinned during that incident
# was itself dropped from the live bookworm/main repo (apt: "Version not found",
# exit 100) and broke every build for ~5h.
#
# 2026-12-15 (rosterbot-frzz): raised from 150.0.7871.100-1~deb12u1, which
# carried all 370 CRITICAL findings of the ECR scan. Current versions exist only
# in bookworm-security, which deletes each version when the next one arrives,
# about once a week. A pin on that live archive would soon break every build.
# So chromium also has a source at snapshot.debian.org, which keeps all versions
# (rosterbot-587u). All other packages keep the live sources and their fixes.
#
# This pin does not expire, and so browser fixes arrive only by hand. To raise it:
#   1. Read the current version:
#      curl -s https://security.debian.org/debian-security/pool/updates/main/c/chromium/
#   2. Set CHROMIUM_VERSION to that version.
#   3. Set CHROMIUM_SNAPSHOT to a UTC time when that version was current, at
#      least two days after Debian published it. The first_seen time at
#      snapshot.debian.org is too early: its index still has the old version.
# The apt-cache check fails the build if the snapshot does not have the pinned
# version. Without it, the live archive would hide a wrong CHROMIUM_SNAPSHOT
# until the next Chromium release, and then every build would fail.
#
# check-valid-until=no applies to the snapshot source only. A snapshot Release
# file is always past its Valid-Until date. apt still verifies its signature.
#
# The headless smoke test below validates each version on the CI build host. It
# can pass locally on Apple Silicon and still crash on Graviton (the .46 case
# above), so a green local build is not proof for CodeBuild.
ARG CHROMIUM_VERSION=156.0.8078.149-1~deb12u1
ARG CHROMIUM_SNAPSHOT=20261212T000000Z
RUN echo "deb [check-valid-until=no signed-by=/usr/share/keyrings/debian-archive-keyring.gpg] http://snapshot.debian.org/archive/debian-security/${CHROMIUM_SNAPSHOT}/ bookworm-security main" \
      > /etc/apt/sources.list.d/snapshot-chromium.list \
 && apt-get -o Acquire::Retries=5 update \
 && { apt-cache madison chromium | grep -F snapshot.debian.org | grep -qF " ${CHROMIUM_VERSION} " \
      || { echo "chromium ${CHROMIUM_VERSION} is not in snapshot ${CHROMIUM_SNAPSHOT}" >&2; exit 1; }; } \
 && apt-get -o Acquire::Retries=5 install -y --no-install-recommends \
      chromium=${CHROMIUM_VERSION} chromium-common=${CHROMIUM_VERSION} chromium-sandbox=${CHROMIUM_VERSION} \
      ca-certificates tini curl \
 && apt-mark hold chromium chromium-common chromium-sandbox \
 && rm -rf /var/lib/apt/lists/* /etc/apt/sources.list.d/snapshot-chromium.list \
 && rm -f /usr/lib/*/libLLVM-15.so* \
 && chromium --headless=new --disable-gpu --no-sandbox --dump-dom \
      'data:text/html,<h1>render-ok</h1>' | grep -q render-ok
ENV CHROME_BIN=/usr/bin/chromium
WORKDIR /app
COPY --from=build /out/rosterbot /app/rosterbot
COPY entrypoint.sh /app/entrypoint.sh
# entrypoint.sh runs the bot under coreutils `timeout`. Fail the BUILD if the
# base image ever stops shipping it, rather than every job at launch.
RUN chmod +x /app/entrypoint.sh && command -v timeout
ENTRYPOINT ["/usr/bin/tini", "--", "/app/entrypoint.sh"]
