# Live TV Home DVR: a small image for NAS boxes and Raspberry Pis (amd64, arm64, armv7).
# Go cross-compiles, so the build stage runs on the builder's own platform.
FROM --platform=$BUILDPLATFORM golang:1.25-alpine AS build
WORKDIR /src
COPY . .
ARG TARGETOS TARGETARCH TARGETVARIANT VERSION=dev
RUN GOARM=${TARGETVARIANT#v} CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/livetvhomedvr .

# Comskip, the long-standing commercial finder (logos, black frames, silence, scene changes), for
# antenna recordings. Alpine doesn't package it or the argtable3 library it needs, so both are built
# here, pinned, and only the program is copied into the image below.
FROM alpine:3.20 AS comskip
ARG ARGTABLE=3.3.1 COMSKIP=0b0785b320dc15a3cf497a7ed6731a930debee94
RUN apk add --no-cache build-base autoconf automake libtool pkgconf cmake curl ffmpeg-dev
RUN mkdir -p /tmp/argtable /tmp/comskip /out \
 && curl -fsSL https://github.com/argtable/argtable3/releases/download/v${ARGTABLE}/argtable-v${ARGTABLE}.tar.gz \
      | tar xz -C /tmp/argtable --strip-components=1 \
 && cmake -S /tmp/argtable -B /tmp/argtable/build -DCMAKE_BUILD_TYPE=Release -DBUILD_SHARED_LIBS=OFF \
      -DARGTABLE3_ENABLE_TESTS=OFF -DARGTABLE3_ENABLE_EXAMPLES=OFF -DCMAKE_INSTALL_PREFIX=/usr/local -DCMAKE_INSTALL_LIBDIR=lib \
 && cmake --build /tmp/argtable/build -j"$(nproc)" \
 && cmake --install /tmp/argtable/build
RUN curl -fsSL https://github.com/erikkaashoek/Comskip/archive/${COMSKIP}.tar.gz | tar xz -C /tmp/comskip --strip-components=1 \
 && cd /tmp/comskip && ./autogen.sh \
 && PKG_CONFIG_PATH=/usr/local/lib/pkgconfig ./configure \
 && make -j"$(nproc)" \
 && install -m 755 comskip /out/comskip

FROM alpine:3.20
ARG TARGETARCH
# Certificates for the online guide and IPTV over https; time zones so recordings are named in local
# time; ffmpeg to find commercial breaks and convert recordings; on Intel/AMD, the Intel graphics
# drivers so conversion can use the NAS's graphics (VA-API).
RUN apk add --no-cache ca-certificates tzdata ffmpeg  && if [ "$TARGETARCH" = "amd64" ]; then apk add --no-cache intel-media-driver libva-intel-driver; fi
COPY --from=build /out/livetvhomedvr /usr/local/bin/livetvhomedvr
COPY --from=comskip /out/comskip /usr/local/bin/comskip
ENV DVR_CONFIG=/config DVR_RECORDINGS=/recordings DVR_LISTEN=:8866
VOLUME ["/config", "/recordings"]
EXPOSE 8866
ENTRYPOINT ["livetvhomedvr"]
