# SPDX-License-Identifier: Apache-2.0
# Copyright Contributors to the project. See NOTICE.

# Kemi in one image: the kemi process (Go + libcbv2g, the EXI codec of
# EVerest, Apache 2.0) and its own broker (Mosquitto), for arm64 and amd64:
#   docker buildx build --platform linux/arm64,linux/amd64 -t kemi .
FROM golang:1.27-bookworm AS build
ARG LIBCBV2G_TAG=v0.3.2
RUN apt-get update && apt-get install -y --no-install-recommends cmake ninja-build \
    && rm -rf /var/lib/apt/lists/*
RUN git clone --depth 1 --branch ${LIBCBV2G_TAG} https://github.com/EVerest/libcbv2g.git /src/libcbv2g \
    && cmake -S /src/libcbv2g -B /src/libcbv2g/build -G Ninja -DCMAKE_BUILD_TYPE=Release \
       -DCMAKE_POSITION_INDEPENDENT_CODE=ON -DBUILD_SHARED_LIBS=OFF -DCMAKE_INSTALL_PREFIX=/opt/cbv2g \
    && cmake --build /src/libcbv2g/build && cmake --install /src/libcbv2g/build

WORKDIR /src/kemi
COPY go.mod go.sum ./
COPY cmd ./cmd
COPY internal ./internal
ENV CGO_ENABLED=1 CGO_CFLAGS="-I/opt/cbv2g/include" CGO_LDFLAGS="-L/opt/cbv2g/lib"
RUN go mod download \
    && go test ./... \
    && go build -trimpath -ldflags="-s -w" -o /out/kemi ./cmd/kemi \
    && go build -trimpath -ldflags="-s -w" -o /out/fleetgen ./cmd/fleetgen

FROM debian:bookworm-slim
# the base image's packages with their latest fixes, as Imatra's images do
RUN apt-get update && apt-get upgrade -y \
    && apt-get install -y --no-install-recommends mosquitto mosquitto-clients openssl ca-certificates \
    && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/kemi /usr/local/bin/kemi
# the device generator, for the bench (deploy/bench): simulated devices only
COPY --from=build /out/fleetgen /usr/local/bin/fleetgen
COPY deploy/kemi-run.sh /usr/local/bin/kemi-run
COPY deploy/pki.sh /usr/local/bin/kemi-pki
RUN chmod 0755 /usr/local/bin/kemi-run /usr/local/bin/kemi-pki && mkdir -p /data
VOLUME /data
# 8883: devices (TLS, client certificate) in the home network; 8080: the local API
EXPOSE 8883 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s CMD ["/usr/local/bin/kemi", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/kemi-run"]
