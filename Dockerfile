# Cross-compiles on the build host (pure Go, no cgo), so multi-arch builds need no emulation.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
RUN CGO_ENABLED=0 go test ./...
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /valheim-stats .

# static: CA certs for Discord HTTPS; tzdata is embedded in the binary.
FROM gcr.io/distroless/static:nonroot
COPY --from=build /valheim-stats /valheim-stats
ENTRYPOINT ["/valheim-stats"]
CMD ["serve", "-db", "/data/stats.db", "-listen", ":5514"]
