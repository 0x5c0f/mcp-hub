# syntax=docker/dockerfile:1
FROM golang:1.25-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath \
    -ldflags "-s -w -X github.com/0x5c0f/mcp-hub/internal/cli.Version=${VERSION}" \
    -o /out/mcp-hub ./cmd/mcp-hub

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/mcp-hub /mcp-hub
VOLUME ["/etc/mcp-hub"]
EXPOSE 8080
USER nonroot:nonroot
# Container config must use allow_remote: true, auth.enabled: true, a token, and
# allowed_hosts for the published host; --listen binds inside the container.
ENTRYPOINT ["/mcp-hub", "serve", "--config", "/etc/mcp-hub/config.yaml", "--listen", "0.0.0.0:8080"]
