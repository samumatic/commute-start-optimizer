# syntax=docker/dockerfile:1
# Build stage runs natively on the CI runner and cross-compiles for each target
# platform (pure Go, CGO off), so arm64 never runs under QEMU emulation.
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" -o /out/wannlos ./cmd/wannlos \
 && mkdir /out/data

# No config, addresses or keys in the image: everything is set in the web UI and stored in /data.
# distroless/static = CA certs + passwd for nonroot, ~0.7 MB on top of the binary.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/wannlos /wannlos
# Pre-create /data owned by nonroot so a fresh named volume is writable.
COPY --from=build --chown=65532:65532 /out/data /data
VOLUME /data
ENV COMMUTE_DB=/data/wannlos.db COMMUTE_LISTEN=:8080
EXPOSE 8080
USER nonroot:nonroot
ENTRYPOINT ["/wannlos"]
CMD ["serve"]
