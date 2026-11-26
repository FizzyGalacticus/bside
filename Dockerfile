# syntax=docker/dockerfile:1

# BuildKit (CI, buildx) sets BUILDPLATFORM itself; the default only applies to
# Docker's legacy builder.
ARG BUILDPLATFORM=linux/amd64

# ---- build ----
# The build stage runs on the builder's native platform and cross-compiles
# (pure Go, no cgo), so multi-arch images don't need slow emulation.
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
RUN apk add --no-cache ca-certificates
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/bside ./cmd/bside \
 && mkdir -p /out/data /out/tmp && chmod 1777 /out/tmp

# ---- runtime: just the static binary, CA roots and a data dir ----
FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/tmp /tmp
COPY --from=build --chown=65532:65532 /out/data /data
COPY --from=build /out/bside /bside
USER 65532:65532
ENV BSIDE_ADDR=:8080 \
    BSIDE_DB_DRIVER=sqlite \
    BSIDE_DB_DSN=/data/bside.db
VOLUME /data
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s CMD ["/bside", "healthcheck"]
ENTRYPOINT ["/bside"]
CMD ["serve"]
