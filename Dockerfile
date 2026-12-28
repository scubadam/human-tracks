# Multi-stage, multi-arch Dockerfile for human-tracks
FROM --platform=$BUILDPLATFORM golang:1.27-bookworm AS builder

ARG TARGETOS
ARG TARGETARCH

WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY cmd/ cmd/
COPY internal/ internal/
COPY web/ web/

RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64} \
    go build -trimpath -ldflags="-s -w -extldflags '-static'" -o /human-tracks ./cmd/human-tracks

FROM gcr.io/distroless/static-debian12:nonroot

LABEL org.opencontainers.image.title="human-tracks" \
      org.opencontainers.image.description="Open-source AI music filter & auto-skipper for Android Auto, YouTube Music, Google Home Cast speakers, and Home Assistant" \
      org.opencontainers.image.source="https://github.com/scubadam/human-tracks" \
      org.opencontainers.image.licenses="AGPL-3.0-only"

WORKDIR /
COPY --from=builder /human-tracks /human-tracks

ENV HUMAN_TRACKS_LISTEN=:8080
EXPOSE 8080
VOLUME ["/data"]

USER nonroot:nonroot
ENTRYPOINT ["/human-tracks"]
