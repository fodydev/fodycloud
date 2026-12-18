# FodyCloud control plane image.
FROM golang:1.27.5-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY docs ./docs
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.Version=${VERSION}" -o /out/fodycloud ./cmd/fodycloud

# The exact source this image is built from (the build context: everything
# OpenTofu ships, see terraform/files.tf), served at <domain>/source as
# required by the AGPL-3.0 (section 13).
FROM golang:1.27.5-alpine AS source
ARG VERSION=dev
COPY . /source/fodycloud-${VERSION}
RUN tar -czf /fodycloud-source.tar.gz -C /source "fodycloud-${VERSION}"

# Runtime: docker CLI + buildx plugin (to build and run student apps through the
# host daemon), git (clone public repositories) and the Railpack CLI (planning).
FROM docker:29.10.2-cli
ARG RAILPACK_VERSION=0.46.1
ARG RAILPACK_SHA256=3430e5a918f53b8a55aa3a9ee7f8265c1438947ecc587bc7491397cf1d372a60
RUN apk add --no-cache git ca-certificates tzdata \
 && wget -qO /tmp/railpack.tgz "https://github.com/railwayapp/railpack/releases/download/v${RAILPACK_VERSION}/railpack-v${RAILPACK_VERSION}-x86_64-unknown-linux-musl.tar.gz" \
 && echo "${RAILPACK_SHA256}  /tmp/railpack.tgz" | sha256sum -c - \
 && tar -xzf /tmp/railpack.tgz -C /usr/local/bin railpack \
 && rm /tmp/railpack.tgz \
 && railpack --version
# mise (MIT), which `railpack prepare` runs to resolve versions. Railpack
# looks for /tmp/railpack/mise/mise-<version> and, when it's missing,
# downloads it from GitHub (about 20 MB, no checksum) on every new server or
# container: slow or failing on poor links. MISE_VERSION must match Railpack's
# core/mise/version.txt for RAILPACK_VERSION (the e2e suite checks that no
# other mise is downloaded).
ARG MISE_VERSION=2026.12.3
ARG MISE_SHA256=17e3120b67781b93da3d49c0dc62e287f2576e338b32f5d1c3095c9de7d2ba1e
RUN wget -qO /tmp/mise.tgz "https://github.com/jdx/mise/releases/download/v${MISE_VERSION}/mise-v${MISE_VERSION}-linux-x64-musl.tar.gz" \
 && echo "${MISE_SHA256}  /tmp/mise.tgz" | sha256sum -c - \
 && mkdir -p /tmp/railpack/mise /usr/share/licenses/mise \
 && tar -xzf /tmp/mise.tgz -C /tmp mise/bin/mise mise/LICENSE \
 && mv /tmp/mise/bin/mise "/tmp/railpack/mise/mise-${MISE_VERSION}" \
 && mv /tmp/mise/LICENSE /usr/share/licenses/mise/LICENSE \
 && rm -rf /tmp/mise /tmp/mise.tgz \
 && "/tmp/railpack/mise/mise-${MISE_VERSION}" --version \
 # The sandbox (internal/builder/sandbox.go) runs railpack as nobody: mise
 # keeps its locks and caches next to its binary. Sticky, like /tmp, so the
 # binary itself can't be replaced.
 && chmod 1777 /tmp/railpack /tmp/railpack/mise
COPY --from=build /out/fodycloud /usr/local/bin/fodycloud
COPY --from=source /fodycloud-source.tar.gz /usr/share/fodycloud/source.tar.gz
ENV FC_LISTEN_ADDR=:8080
EXPOSE 8080
ENTRYPOINT ["fodycloud"]
CMD ["serve"]
