# CR Agent for Linux, as one image for both services of the container host (ruling B86, decision 3) and for the connector
# (ruling B88):
#
#   cragent   the agent: talks to the hub, holds the machine key, runs no model code (compose service "agent")
#   crengine  the engine service's runner: starts only the pinned llama-server, on the agent's typed requests, in a container
#             with the GPU and no network, no key, a read-only root and no capabilities (compose service "engine")
#   /opt/cr/engine/<tag>/  the pinned llama.cpp build for Linux, unpacked from upstream's own archives after their SHA-256
#             was checked against engine.lock
#
# Build it with scripts/build-image.ps1, which checks the engine archives first, has Microsoft Defender scan everything the
# image packs, and writes the unsigned image.json for the owner to sign. It never pushes. By hand:
#
#   docker build --platform linux/amd64 --build-context engine=<folder with the two .tar.gz> --build-arg VERSION=0.2.9 -t cr-agent .
#
# Every base is pinned by the digest of its multi-platform index, read from Docker Hub and checked against the index itself.
# Change a digest only to one read and checked the same way.
#   golang:1.24.13-bookworm  sha256:1a6d4452c65dea36aac2e2d606b01b4a029ec90cc1ae53890540ce6173ea77ac (2026-12-08)
#   ubuntu:24.04             sha256:168a88cc61bdd95c8f871e3903d4e0a525e340c2b28a70dadd6d1503ecc7c391 (2026-12-08, the trial's)

FROM golang:1.24.13-bookworm@sha256:1a6d4452c65dea36aac2e2d606b01b4a029ec90cc1ae53890540ce6173ea77ac AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=0.2.9
# TAGS=debug makes the debug image of the local proofs (a local hub, the test key, fakehub): never published.
ARG TAGS=
ENV CGO_ENABLED=0 GOOS=linux GOARCH=amd64
RUN mkdir -p /out/bin \
 && go build -trimpath -tags "${TAGS}" -ldflags "-s -w -X main.version=${VERSION}" -o /out/bin/cragent ./cmd/cragent \
 && go build -trimpath -tags "${TAGS}" -ldflags "-s -w" -o /out/bin/crengine ./cmd/crengine \
 && if [ "${TAGS}" = "debug" ]; then go build -trimpath -tags debug -ldflags "-s -w" -o /out/bin/fakehub ./cmd/fakehub; fi
# The engine archives come from the build context named "engine"; the lock compiled into the tool decides what is accepted.
RUN --mount=type=bind,from=engine,target=/dl go run ./tools/unpackengine -dl /dl -out /out/engine
# libgomp: every CPU backend of the engine and libllama-server-impl.so need it (docs/container-findings.md, section 2). It is
# taken from this pinned Debian image (GCC 12, which has every GOMP and OMP version the engine asks for), so nothing is
# fetched from a package archive.
# The CA certificates the agent checks the hub's, Hugging Face's and GitHub's TLS with: Debian's bundle from the same pinned
# image (the Ubuntu base has none).
RUN mkdir -p /out/lib /out/certs && cp /usr/lib/x86_64-linux-gnu/libgomp.so.1.0.0 /out/lib/ \
 && cp /etc/ssl/certs/ca-certificates.crt /out/certs/

# What the image packs, for the Defender scan before the image is built (scripts/build-image.ps1 exports this stage). Links
# are followed, so a Windows folder can hold it: every link of the engine names a file of the same folder.
FROM build AS scan
RUN cp -rL /out /scan
FROM scratch AS pack
COPY --from=scan /scan/ /

FROM ubuntu:24.04@sha256:168a88cc61bdd95c8f871e3903d4e0a525e340c2b28a70dadd6d1503ecc7c391
ARG ENGINE_TAG=b13056
COPY --from=build /out/lib/libgomp.so.1.0.0 /usr/lib/x86_64-linux-gnu/
COPY --from=build /out/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/bin/ /usr/local/bin/
COPY --from=build /out/engine/ /opt/cr/engine/${ENGINE_TAG}/
# One fixed non-root user for both services (65532, as the connector image had). The three folders the services write are
# its own, so the named volumes mounted there start out writable by it: /run/cr (the sockets), /data (the agent's state),
# /models (written by the agent, mounted read-only into the engine). Nothing else in the image is writable by it.
RUN ln -s libgomp.so.1.0.0 /usr/lib/x86_64-linux-gnu/libgomp.so.1 && ldconfig \
 && test -x /opt/cr/engine/${ENGINE_TAG}/llama-server \
 && groupadd --gid 65532 cr && useradd --uid 65532 --gid 65532 --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin cr \
 && mkdir -p /run/cr /data /models \
 && chown 65532:65532 /run/cr /data /models && chmod 0700 /run/cr /data && chmod 0755 /models
ENV CRAGENT_HOME=/data CR_RUNTIME=container CR_SOCKET_DIR=/run/cr LANG=C.UTF-8
# No USER (protocol 1.3 draft, section 4): the agent starts as root so that a plain folder, which Docker makes owned by root,
# works as /data without a user: line. Its first step, before anything else runs, gives /data and /run/cr (and the model
# folder itself) to 65532 where root owns them, then drops to 65532 for good: no group but its own, every capability cleared,
# no_new_privs set (internal/container/root_linux.go). It needs only CHOWN, SETUID and SETGID for that, which Docker's
# defaults include. A compose file that sets user: itself starts it as that user, and the step does nothing. The engine
# service's runner refuses root: its compose service sets user: "65532" and drops every capability.
WORKDIR /data
ENTRYPOINT ["/usr/local/bin/cragent"]
CMD ["run", "--no-tray", "--models-dir", "/models"]
