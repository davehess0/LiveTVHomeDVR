# Live TV Home DVR: a small image for NAS boxes and Raspberry Pis (amd64, arm64, armv7).
# Go cross-compiles, so the build stage runs on the builder's own platform.
FROM --platform=$BUILDPLATFORM golang:1.23-alpine AS build
WORKDIR /src
COPY . .
ARG TARGETOS TARGETARCH TARGETVARIANT VERSION=dev
RUN GOARM=${TARGETVARIANT#v} CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/livetvhomedvr .

FROM alpine:3.20
# Certificates for the online guide and IPTV over https; time zones so recordings are named in local time.
RUN apk add --no-cache ca-certificates tzdata
COPY --from=build /out/livetvhomedvr /usr/local/bin/livetvhomedvr
ENV DVR_CONFIG=/config DVR_RECORDINGS=/recordings DVR_LISTEN=:8866
VOLUME ["/config", "/recordings"]
EXPOSE 8866
ENTRYPOINT ["livetvhomedvr"]
