# TikTok Listener Service Dockerfile
# Multi-stage build for Node.js/TypeScript service
# NOTE: This Dockerfile is designed to be run from the repository root
# Context: .
# File: ./services/tiktok-listener/Dockerfile

# Build stage
# bookworm (not alpine): tls-impersonate's native addon ships glibc prebuilds
# only — musl falls back to node-gyp and there is no toolchain here. Node 26:
# tls-impersonate's full Chrome ClientHello (incl. compress_certificate) is
# verified complete only on >= 26.4.
FROM node:26-bookworm-slim AS builder

WORKDIR /app

# Copy package files
COPY services/tiktok-listener/package*.json ./
COPY services/tiktok-listener/tsconfig.json ./
# npm ci resolves the file: dependency on this vendored package (see
# vendor/http-cache-semantics/README.md), so it must be present before install.
COPY services/tiktok-listener/vendor/ ./vendor/

# Install dependencies
RUN npm ci

# Copy source code
COPY services/tiktok-listener/src/ ./src/

# Build TypeScript
RUN npm run build

# Production stage — same glibc and Node-floor reasoning as the builder.
FROM node:26-bookworm-slim

WORKDIR /app

# Node 26 before 26.15.1 corrupts memory in JSON.parse on malformed input
# (CVE-2026-143945, remote code execution). The tag floats within 26.x, so refuse
# to build on a stale cached base.
RUN ["node", "-e", "const [a, b, c] = process.versions.node.split('.').map(Number); if (a === 26 && (b < 15 || (b === 15 && c < 1))) { console.error('Node ' + process.version + ' is affected by CVE-2026-143945, need >= 26.15.1'); process.exit(1); }"]

# Install production dependencies only
COPY services/tiktok-listener/package*.json ./
COPY services/tiktok-listener/vendor/ ./vendor/
RUN npm ci --omit=dev && npm cache clean --force

# Copy built files from builder
COPY --from=builder /app/dist ./dist
COPY LICENSE ./LICENSE

# Create non-root user
RUN addgroup --system --gid 1001 nodejs && \
    adduser --system --uid 1001 --ingroup nodejs nodejs

# Change ownership
RUN chown -R nodejs:nodejs /app

USER nodejs

# Expose port
EXPOSE 8089

# Health check
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
  CMD node -e "require('http').get('http://localhost:8089/health/live', (r) => { process.exit(r.statusCode === 200 ? 0 : 1); }).on('error', () => process.exit(1));"

# Start service
CMD ["node", "dist/index.js"]
