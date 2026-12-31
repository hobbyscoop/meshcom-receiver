FROM --platform=$BUILDPLATFORM golang:1.27-bookworm AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY meshcom ./meshcom
COPY igate ./igate
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /meshcom-igate ./cmd/meshcom-igate

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /meshcom-igate /usr/local/bin/meshcom-igate
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/meshcom-igate"]
