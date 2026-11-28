# Remote secretengine/v1 container image for HashiCorp Vault and OpenBao.
# Build: docker build -f secret-engines/vault/Dockerfile -t archie-ext-vault:v1.2.0 .

FROM golang:1.27-trixie AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /usr/local/bin/vault ./secret-engines/vault

FROM gcr.io/distroless/static-debian12:nonroot
LABEL org.opencontainers.image.title="archie-ext-vault" \
      org.opencontainers.image.description="HashiCorp Vault and OpenBao secret engine extension for Archie"
COPY --from=builder /usr/local/bin/vault /vault
ENTRYPOINT ["/vault"]
