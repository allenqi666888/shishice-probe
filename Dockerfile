FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal
ARG VERSION=0.1.0-dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /probe ./cmd/probe

FROM alpine:3.22
RUN apk add --no-cache ca-certificates \
    && mkdir /data /config \
    && chown 65532:65532 /data
COPY --from=build /probe /usr/local/bin/probe
COPY examples/checks.json /config/checks.json
USER 65532:65532
WORKDIR /data
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/probe"]
CMD ["serve", "--config", "/config/checks.json", "--listen", "0.0.0.0:8080", "--data", "/data/results.json"]
