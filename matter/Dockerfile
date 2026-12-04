# SPDX-License-Identifier: Apache-2.0
# Copyright Contributors to the project. See NOTICE.

# kemi-matter: the Matter bridge, a separate image next to Kemi.
FROM node:22-bookworm-slim AS build
WORKDIR /src
COPY package.json package-lock.json tsconfig.json ./
RUN npm ci
COPY src ./src
COPY test ./test
RUN npm test && npm prune --omit=dev

FROM node:22-bookworm-slim
# the base image's packages with their latest fixes
RUN apt-get update && apt-get upgrade -y && rm -rf /var/lib/apt/lists/*
# npm and npx are not used at runtime (their bundled modules carry CVEs)
RUN rm -rf /usr/local/lib/node_modules/npm /usr/local/lib/node_modules/corepack \
    /usr/local/bin/npm /usr/local/bin/npx /usr/local/bin/corepack
WORKDIR /app
COPY --from=build /src/package.json ./
COPY --from=build /src/node_modules ./node_modules
COPY --from=build /src/dist/src ./dist/src
ENV NODE_ENV=production MATTER_STORAGE_PATH=/data/matter
# /data owned by the user the bridge runs as: a new volume takes the owner of
# the image's directory; without it the bridge cannot write its storage (EACCES)
RUN mkdir -p /data && chown node:node /data
VOLUME /data
# 5540/udp: Matter (IPv6, operational); mDNS 5353/udp for discovery
USER node
ENTRYPOINT ["node", "/app/dist/src/main.js"]
