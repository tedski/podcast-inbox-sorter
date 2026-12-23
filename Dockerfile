# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.26.4-bookworm AS build
ARG TARGETOS=linux
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal

RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w -X github.com/tedski/podcast-inbox-sorter/internal/observability.Version=${VERSION}" \
    -o /out/podcast-inbox-sorter ./cmd/podcast-inbox-sorter

FROM gcr.io/distroless/static-debian12:nonroot
LABEL org.opencontainers.image.title="podcast-inbox-sorter" \
      org.opencontainers.image.source="https://github.com/tedski/podcast-inbox-sorter"

COPY --from=build /out/podcast-inbox-sorter /usr/local/bin/podcast-inbox-sorter

USER 65532:65532
EXPOSE 9720

HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
  CMD ["/usr/local/bin/podcast-inbox-sorter", "healthcheck"]

ENTRYPOINT ["/usr/local/bin/podcast-inbox-sorter"]
CMD ["run"]
