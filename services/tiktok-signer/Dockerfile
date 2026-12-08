# TikTok Signer Service Dockerfile
# Multi-stage build for Node.js/TypeScript service with bundled Chromium.
# NOTE: This Dockerfile is designed to be run from the repository root
# Context: .
# File: ./services/tiktok-signer/Dockerfile

# Build stage
FROM node@sha256:d20a7b8b4184bf74fe77499b5460a3d69e582bc733d50287e40c3fe791764851 AS builder

WORKDIR /app

# Copy package files
COPY services/tiktok-signer/package*.json ./
COPY services/tiktok-signer/tsconfig.json ./

# Install dependencies (tsc lives in devDependencies)
RUN npm ci

# Copy source and vendored signing assets
COPY services/tiktok-signer/src/ ./src/
COPY services/tiktok-signer/vendor/ ./vendor/

# Build TypeScript
RUN npm run build

# Brotli stage: bookworm's libbrotli1 (1.0.9) carries CVE-2026-111497, an
# out-of-bounds write in the decoder, and Debian has no fixed package yet.
# Chromium decodes untrusted brotli (Content-Encoding: br, WOFF2 fonts) with
# the system libbrotlidec, so build upstream 1.0.10 (same ABI series) and let
# it shadow the distro copy. Drop this stage once bookworm ships a fixed
# libbrotli1.
#
# REPRODUCIBILITY: this image is pinned end to end. The base images are
# pinned by digest, and Chromium is not installed from the apt archives at
# all — it is downloaded as a fixed version from snapshot.debian.org. TikTok's
# session gate scores the browser fingerprint, so what browser the image runs
# is a capture-relevant fact, not a build detail: a rebuild that silently
# moves Chromium can invalidate every capture at once. (The 2026-11-20
# warm-capture outage, ALERT-78a0f8c9fcd57179, was later shown to NOT be a
# rebuild: the rolled-out image was byte-identical in Chromium, libraries and
# packages to the one it replaced, and the failure points to direct-egress IP
# gating instead — see the ADR-0052 note. The pin exists so the fingerprint
# can never drift silently, whatever the next outage turns out to be.) Cost
# of the pin: Chromium decodes untrusted input, so the pin freezes its
# security updates until someone deliberately re-bumps
# SNAPSHOT_CHROMIUM_VERSION; the procedure is in the README under "Bumping
# the pinned Chromium".
FROM debian@sha256:311f7a192fd9a92b165a86b32fa3aae9005b11849bfb1db2d4fd784559ee464f AS brotli
RUN apt-get update && \
    apt-get install -y --no-install-recommends cmake gcc libc6-dev make && \
    rm -rf /var/lib/apt/lists/*
ADD --checksum=sha256:b517ebdb5266b963d28d6e639b973479874ec72086deb6ee4a2d639e1b13606b \
    https://github.com/google/brotli/archive/refs/tags/v1.0.10.tar.gz /tmp/brotli.tar.gz
RUN tar -xzf /tmp/brotli.tar.gz -C /tmp && \
    cmake -S /tmp/brotli-1.0.10 -B /tmp/build -DCMAKE_BUILD_TYPE=Release -DCMAKE_INSTALL_PREFIX=/usr/local && \
    cmake --build /tmp/build -j"$(nproc)" && \
    cmake --install /tmp/build

# Production stage: Chromium is required for the signing session. Bookworm
# (not alpine) because puppeteer's bundled chromium needs glibc.
FROM node@sha256:d20a7b8b4184bf74fe77499b5460a3d69e582bc733d50287e40c3fe791764851

# Chromium comes from the Debian snapshot archive (see the brotli stage's
# REPRODUCIBILITY note): the archive state of 20261120T001310Z, pinned by
# the archive's own pool paths. Fetched as files instead of via sources.list
# so apt can never upgrade the browser in a later RUN, and so the image does
# not depend on snapshot.debian.org being reachable for every apt
# transaction. All three .deb exist at this path on snapshot.debian.org;
# re-verify when bumping.
ARG SNAPSHOT_TS=20261120T001310Z
ARG SNAPSHOT_CHROMIUM_VERSION=156.0.8078.79-1~deb12u1
ARG SNAPSHOT_BASE_URL=https://snapshot.debian.org/archive/debian-security/${SNAPSHOT_TS}/pool/updates/main/c/chromium
# Remaining runtime dependencies of the pinned Chromium, from the live
# archive: ordinary libraries whose rebuild is harmless to the fingerprint.
# Installed BEFORE the pinned browser .deb so apt's dependency resolution
# sees a consistent tree (the browser's deps must be present, or installable,
# when dpkg unpacks it).
# Xvfb + llvmpipe passes TikTok's session gate (measured 2026-09-15; the
# earlier failures were --disable-gpu/SwiftShader, not software GL). The
# entrypoint starts X on the node GPU when /dev/dri is passed through,
# falling back to Xvfb otherwise.
# No Vulkan/lavapipe stack: the ANGLE-on-Vulkan viewer args that needed it
# wedge the page (see viewer.ts); it was removed with them.
RUN apt-get update && \
    apt-get install -y --no-install-recommends \
      xvfb \
      xauth \
      x11-utils \
      mesa-utils \
      libgl1-mesa-dri \
      libgl1 \
      libegl1 \
      libglx-mesa0 \
      fonts-liberation \
      libasound2 \
      libatk-bridge2.0-0 \
      libatk1.0-0 \
      libcups2 \
      libdbus-1-3 \
      libdrm2 \
      libgbm1 \
      libnspr4 \
      libnss3 \
      libx11-6 \
      libxcomposite1 \
      libxdamage1 \
      libxext6 \
      libxfixes3 \
      libxkbcommon0 \
      libxrandr2 \
      libopenh264-7 \
      libatspi2.0-0 \
      libcairo2 \
      libdav1d6 \
      libdouble-conversion3 \
      libexpat1 \
      libflac12 \
      libfontconfig1 \
      libfreetype6 \
      libglib2.0-0 \
      libgtk-3-0 \
      libharfbuzz-subset0 \
      libharfbuzz0b \
      libjpeg62-turbo \
      liblcms2-2 \
      libminizip1 \
      libopenjp2-7 \
      libopus0 \
      libpango-1.0-0 \
      libpulse0 \
      libudev1 \
      libxcb1 \
      libxnvctrl0 \
    && rm -rf /var/lib/apt/lists/*

RUN apt-get update && \
    apt-get install -y --no-install-recommends ca-certificates curl xz-utils && \
    for p in chromium chromium-common chromium-sandbox; do \
      curl -fsSL "${SNAPSHOT_BASE_URL}/${p}_${SNAPSHOT_CHROMIUM_VERSION}_amd64.deb" -o "/tmp/${p}.deb"; \
    done && \
    dpkg -i /tmp/chromium-common.deb /tmp/chromium-sandbox.deb /tmp/chromium.deb; \
    rm -rf /var/lib/apt/lists/*

# Patched brotli (see the brotli stage). /usr/local/lib is searched before the
# multiarch dir, so after ldconfig Chromium and every other consumer resolve
# the fixed copy; the build fails if Chromium still links the distro one or
# cannot resolve every symbol against the replacement.
COPY --from=brotli /usr/local/lib/libbrotli*.so.1* /usr/local/lib/
RUN ldconfig && \
    ldd /usr/lib/chromium/chromium | grep -q '/usr/local/lib/libbrotlidec.so.1' && \
    LD_BIND_NOW=1 /usr/lib/chromium/chromium --version

ENV PUPPETEER_SKIP_DOWNLOAD=true \
    PUPPETEER_EXECUTABLE_PATH=/usr/bin/chromium \
    SIGNER_USER_DATA_DIR=/home/signer/.chrome-profile

WORKDIR /app

# Install production dependencies only
COPY services/tiktok-signer/package*.json ./
RUN npm ci --omit=dev && npm cache clean --force

# Copy built files and vendored signing assets
COPY --from=builder /app/dist ./dist
COPY --from=builder /app/vendor ./vendor
COPY --from=builder /app/node_modules ./node_modules
COPY LICENSE ./LICENSE

# Create non-root user with a writable home for the browser profile
RUN addgroup --system --gid 1001 nodejs && \
    adduser --system --uid 1001 --ingroup nodejs --home /home/signer nodejs && \
    mkdir -p /home/signer/.chrome-profile && \
    chown -R nodejs:nodejs /app /home/signer

USER nodejs

EXPOSE 8092

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
  CMD node -e "require('http').get('http://localhost:8092/health/live', (r) => { process.exit(r.statusCode === 200 ? 0 : 1); }).on('error', () => process.exit(1));"

# Starts the display (node GPU when /dev/dri exists, else Xvfb), then the
# service. Page mode needs the display before the viewer browser launches.
# --chmod keeps this a single layer after USER nodejs (RUN chmod would fail
# unprivileged).
COPY --chmod=0755 services/tiktok-signer/entrypoint.sh /app/entrypoint.sh

CMD ["/app/entrypoint.sh"]
