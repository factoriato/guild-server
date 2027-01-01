# One build stage compiles every Guild service; each service is its own
# final stage:  docker build --target squire -t guild/squire .
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY internal ./internal
COPY services ./services
ARG VERSION=dev
ARG COMMIT=unknown
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath \
      -ldflags "-s -w -X github.com/factoriato/guild-server/internal/version.Version=${VERSION} -X github.com/factoriato/guild-server/internal/version.Commit=${COMMIT}" \
      -o /out/ ./services/squire/cmd/squire ./services/lantern/cmd/lantern ./services/crossroads/cmd/crossroads ./services/relay/cmd/relay

FROM gcr.io/distroless/static-debian12:nonroot AS base
USER nonroot:nonroot

FROM base AS squire
COPY --from=build /out/squire /usr/local/bin/squire
EXPOSE 8080
HEALTHCHECK --interval=10s --timeout=4s --retries=6 CMD ["/usr/local/bin/squire", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/squire"]

FROM base AS lantern
COPY --from=build /out/lantern /usr/local/bin/lantern
EXPOSE 8081
HEALTHCHECK --interval=10s --timeout=4s --retries=6 CMD ["/usr/local/bin/lantern", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/lantern"]

FROM base AS crossroads
COPY --from=build /out/crossroads /usr/local/bin/crossroads
EXPOSE 8082
HEALTHCHECK --interval=10s --timeout=4s --retries=6 CMD ["/usr/local/bin/crossroads", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/crossroads"]

FROM base AS relay
COPY --from=build /out/relay /usr/local/bin/relay
EXPOSE 7777/udp 8083
HEALTHCHECK --interval=10s --timeout=4s --retries=6 CMD ["/usr/local/bin/relay", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/relay"]
