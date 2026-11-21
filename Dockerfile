# Stage 1: Build static binary
FROM golang:1.25-alpine AS builder

WORKDIR /src

# Pre-copy go.mod and go.sum for module cache
COPY go.mod go.sum* ./
RUN go mod download

# Copy source tree
COPY . .

# Build static binary with CGO disabled and symbols stripped
RUN CGO_ENABLED=0 GOOS=linux go build \
    -trimpath \
    -ldflags="-s -w" \
    -o /bin/proxy ./cmd/proxy

# Stage 2: Minimal non-root distroless container
FROM gcr.io/distroless/static-debian12:nonroot

USER nonroot:nonroot

COPY --from=builder /bin/proxy /bin/proxy

EXPOSE 8443 8080 9102

ENTRYPOINT ["/bin/proxy"]
