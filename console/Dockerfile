# The kurnik console: Headlamp with the kurnik plugin. `kurnik console`
# runs it on the user's machine with their own kubeconfig.
#
#   docker build -t kurnik-console:dev console/
#
# Headlamp is pinned to the release the plugin is tested with (README).
ARG HEADLAMP_IMAGE=ghcr.io/headlamp-k8s/headlamp:v0.46.0@sha256:8a0ef97527544baa2b35825940ddf4db6e2d09c30cd5aa31fd269ff604cc8b75
ARG NODE_IMAGE=node:22@sha256:9e8b1147e80ab337b0f2f41bfac690fea276ca07260da6131096cee403152d63

FROM ${NODE_IMAGE} AS build
WORKDIR /console
COPY package.json package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY . .
RUN npm run build \
 && mkdir -p /out/kurnik \
 && cp -r dist/. package.json /out/kurnik/

FROM ${HEADLAMP_IMAGE}
COPY --from=build /out/kurnik /headlamp/plugins/kurnik
