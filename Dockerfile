# syntax=docker/dockerfile:1.29@sha256:572cebbc2b15e6f84c077742952674889cb63cd5e9b80abdffcbe587b6f19183
#
# zeroaggro-relay image. Build context: public/ ONLY, so the image can't pick
# up anything from cloud/ (the monorepo boundary). From the repo root:
#
#   docker buildx build --platform linux/amd64,linux/arm64 \
#     --build-arg VERSION=v1.2.3 --build-arg COMMIT=$(git rev-parse HEAD) \
#     -t zeroaggro-relay public
#
# The UI and Go stages run on the build platform and cross-compile, so a
# multi-arch build needs no emulation. Base images are pinned by digest;
# docs/release.md says how to update them.

FROM --platform=$BUILDPLATFORM node:22.24.0-alpine@sha256:2dcba0c1231f6aeb65339ab6c76a46f4c1e5f697de5a48243abdcbf50edbc498 AS ui
WORKDIR /src/ui
COPY ui/package.json ui/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY ui/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine@sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1 AS build
ENV GOWORK=off GOTOOLCHAIN=local
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=ui /src/ui/dist ./ui/dist
ARG TARGETOS TARGETARCH VERSION=dev COMMIT=unknown SOURCE_DATE_EPOCH="" BUILT_AT=""
RUN GOOS=$TARGETOS GOARCH=$TARGETARCH VERSION=$VERSION COMMIT=$COMMIT SOURCE_DATE_EPOCH=$SOURCE_DATE_EPOCH BUILT_AT=$BUILT_AT \
		sh scripts/go-build-release.sh /out/zeroaggro-relay ./cmd/relay embedui \
	&& sh scripts/verify-embedded-ui.sh ui/dist /out/zeroaggro-relay \
	&& mkdir -p /out/data /out/config

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
ARG VERSION=dev COMMIT=unknown
LABEL org.opencontainers.image.title="zeroaggro-relay" \
	org.opencontainers.image.description="ZeroAggro relay: local-first home hub" \
	org.opencontainers.image.source="https://git.finalfactory.de/FinalFactory/ZeroAggro" \
	org.opencontainers.image.version="$VERSION" \
	org.opencontainers.image.revision="$COMMIT" \
	org.zeroaggro.relay.db-commands="1"
# org.zeroaggro.relay.db-commands: the binary has the "backup" and "db"
# commands at that interface version (cmd/relay/dbcmd.go); the host updater
# runs them only in an image that declares it (internal/hostupdate/sqlite.go).
COPY --from=build /out/zeroaggro-relay /usr/local/bin/zeroaggro-relay
# Writable by the nonroot user (65532): mount the SQLite database here.
COPY --from=build --chown=65532:65532 /out/data /var/lib/zeroaggro
COPY --from=build /out/config /etc/zeroaggro
# The image is updated by the host updater or by pulling a new one: a relay
# in it never updates its own binary (internal/selfupdate.ContainerEnv).
ENV ZEROAGGRO_IN_CONTAINER=1
USER 65532:65532
# The config must set listen_addr to 0.0.0.0:8080 (the default 127.0.0.1
# is unreachable from outside the container) and db_path under
# /var/lib/zeroaggro.
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/zeroaggro-relay"]
CMD ["-config", "/etc/zeroaggro/relay.json"]
