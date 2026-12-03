# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS=linux
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w -X main.version=$VERSION" -o /out/zen-blackhole ./cmd/zen-blackhole
RUN mkdir /out/work && chown 65532:65532 /out/work

FROM scratch
COPY --from=build /out/zen-blackhole /zen-blackhole
COPY --from=build --chown=65532:65532 /out/work /work
USER 65532:65532
STOPSIGNAL SIGTERM
ENTRYPOINT ["/zen-blackhole"]
