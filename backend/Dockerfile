# syntax=docker/dockerfile:1
# One image for every backend binary (architecture §2): api, worker,
# mockprovider, setup and eval. Compose picks the binary per service.

FROM golang:1.27.5-trixie AS build
WORKDIR /src
ENV CGO_ENABLED=0 GOFLAGS=-mod=readonly GOTOOLCHAIN=local
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/...

# Alpine rather than distroless: busybox wget serves the Compose healthchecks.
FROM alpine:3.25.1
RUN addgroup -S -g 10001 app && adduser -S -D -H -u 10001 -G app app
COPY --from=build /out/ /app/
USER 10001:10001
CMD ["/app/api"]
