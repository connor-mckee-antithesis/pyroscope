# syntax=docker/dockerfile:1
# The workload's driver, built with Antithesis coverage instrumentation.
# Build context: the repository root (the driver uses the local api module).

FROM golang:1-trixie AS build
RUN go install github.com/antithesishq/antithesis-sdk-go/tools/antithesis-go-toolexec@v0.9.0
WORKDIR /src
COPY api/go.mod api/go.sum api/
COPY antithesis/pyroscope/driver/go.mod antithesis/pyroscope/driver/go.sum antithesis/pyroscope/driver/
WORKDIR /src/antithesis/pyroscope/driver
RUN --mount=type=cache,target=/go/pkg/mod go mod download
WORKDIR /src
COPY api/ api/
COPY antithesis/pyroscope/driver/ antithesis/pyroscope/driver/
WORKDIR /src/antithesis/pyroscope/driver
ENV CGO_ENABLED=1
RUN --mount=type=cache,target=/go/pkg/mod \
    go build -toolexec=antithesis-go-toolexec -o /out/driver .
RUN n="$(go tool nm /out/driver | grep -c 'voidstarHandler).init_coverage')" && \
    echo "init_coverage symbols: $n" && test "$n" -gt 0

FROM debian:trixie-slim
RUN apt-get update && \
    apt-get install -y --no-install-recommends ca-certificates curl jq procps && \
    rm -rf /var/lib/apt/lists/*
COPY --from=build /out/driver /usr/local/bin/driver
COPY --from=build /symbols /symbols
COPY antithesis/pyroscope/driver/first_start_workload antithesis/pyroscope/driver/serial_driver_wait /opt/antithesis/test/v1/main/
RUN chmod 755 /opt/antithesis/test/v1/main/* && mkdir -p /workload
CMD ["/usr/local/bin/driver"]
