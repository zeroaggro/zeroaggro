# syntax=docker/dockerfile:1.29@sha256:572cebbc2b15e6f84c077742952674889cb63cd5e9b80abdffcbe587b6f19183
#
# zeroaggro-updater sidecar image: the host updater with the docker CLI and
# the Compose plugin, for relay hosts without systemd (docs/host-updater.md,
# "Sidecar"). Build context: public/ ONLY (the monorepo boundary). From the
# repo root, at a release tag:
#
#   docker build -f public/updater.Dockerfile \
#     --build-arg VERSION=v1.2.3 --build-arg COMMIT=$(git rev-parse HEAD) \
#     -t zeroaggro-updater:v1.2.3 public
#
# It is not published yet and never updates itself: the updater's own
# release artifact is #114 slice 4b. Until then the operator builds it from
# a checked-out release and replaces it by hand. Base images are pinned by
# digest (docs/release.md, "Updating a pinned base image").

FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine@sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1 AS build
ENV GOWORK=off GOTOOLCHAIN=local
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG TARGETOS TARGETARCH VERSION=dev COMMIT=unknown
RUN GOOS=$TARGETOS GOARCH=$TARGETARCH VERSION=$VERSION COMMIT=$COMMIT \
		sh scripts/go-build-release.sh /out/zeroaggro-updater ./cmd/zeroaggro-updater

# docker 28.5.2 CLI and Compose 2.40.3 on Alpine, all root-owned: the
# updater's trust checks (owner, mode, ancestors of the docker binary, the
# PATH and plugin directories) hold inside the container as on a host.
FROM docker:28.5.2-cli@sha256:625d9431a9f54c5a2bc90f24f0e1c3d55b1349fd857dd85035f98c2c9acbdd4d
ARG VERSION=dev COMMIT=unknown
LABEL org.opencontainers.image.title="zeroaggro-updater" \
	org.opencontainers.image.description="ZeroAggro host updater (sidecar)" \
	org.opencontainers.image.source="https://git.finalfactory.de/FinalFactory/ZeroAggro" \
	org.opencontainers.image.version="$VERSION" \
	org.opencontainers.image.revision="$COMMIT"
COPY --from=build --chown=0:0 --chmod=0755 /out/zeroaggro-updater /usr/local/bin/zeroaggro-updater
# /usr/bin/docker as on Docker's Debian and Ubuntu packages, so one config
# (docker:, backup_command) serves the timer and the sidecar. Root's own;
# the updater resolves it and checks the real file.
RUN ln -s /usr/local/bin/docker /usr/bin/docker
# Root: it drives the Docker socket and writes the override file and its
# state, all root-owned (as the systemd unit runs it).
USER 0:0
ENTRYPOINT ["/usr/local/bin/zeroaggro-updater"]
CMD ["-config", "/etc/zeroaggro/updater-relay.yaml", "-interval", "1h"]
