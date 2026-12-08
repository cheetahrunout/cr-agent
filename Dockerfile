# CR Agent in a container, for connector mode (ruling B88): the agent beside the host's own llama-server. It holds the
# machine key and relays the hub's requests to the one server CR_SERVER names; it runs no model code, so it needs no GPU,
# no model folder and no privileges. The full container of step 7b adds an engine service to this same image.
#
# Both bases are pinned by the digest of their multi-platform index, read from the registries on 2026-12-08 and checked
# against the SHA-256 of the index itself. Change a digest only to one read and checked the same way.
#
# Build (on the owner's PC, never in CI that holds no key): docker build --build-arg VERSION=0.2.9 -t cr-agent .
# The image is trusted by its digest in the compose file (docs/connector.md); there is no self-update inside it.

FROM golang:1.24.13-bookworm@sha256:1a6d4452c65dea36aac2e2d606b01b4a029ec90cc1ae53890540ce6173ea77ac AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=0.2.9
# A static release build for linux-amd64, the one Linux platform hello names. The release build accepts only the
# production hub and starts only with a production release key compiled in, as on Windows.
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/cragent ./cmd/cragent \
 && mkdir -p /out/data

# distroless static, nonroot: no shell, no package manager, user 65532.
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/cragent /cragent
# The state folder: config.json, the machine key (a file of mode 0600) and the logs. Owned by the agent's user, so a named
# volume mounted here starts out writable by it.
COPY --from=build --chown=65532:65532 /out/data /data
ENV CRAGENT_HOME=/data CR_RUNTIME=container
USER 65532:65532
VOLUME ["/data"]
ENTRYPOINT ["/cragent", "--no-tray"]
