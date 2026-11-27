# syntax=docker/dockerfile:1
# Cross-compiles on the build machine, so an arm64 laptop builds Heap's amd64
# image without emulation:
#   docker buildx build --platform linux/amd64,linux/arm64 -t ghcr.io/ianeff/cheap:<tag> --push .
FROM --platform=$BUILDPLATFORM golang:1.27 AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags=-s -o /cheap .

FROM gcr.io/distroless/static-debian12:nonroot
LABEL org.opencontainers.image.source=https://github.com/IanEff/cheap \
      org.opencontainers.image.description="cHeap: launch a container on Heap" \
      org.opencontainers.image.licenses=MIT
COPY --from=build /cheap /cheap
USER 65532:65532
EXPOSE 8090
ENTRYPOINT ["/cheap"]
