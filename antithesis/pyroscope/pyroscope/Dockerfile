# syntax=docker/dockerfile:1
# Pyroscope, built with Antithesis coverage instrumentation.
# Build context: the repository root (see scripts/build.sh).

FROM golang:1-trixie AS build
RUN go install github.com/antithesishq/antithesis-sdk-go/tools/antithesis-go-toolexec@v0.9.0
WORKDIR /src
RUN mkdir -p /symbols
COPY go.mod go.sum ./
COPY api/go.mod api/go.sum api/
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
# The toolexec links the SDK's instrumentation package into every instrumented
# package, so the module must require the SDK. Add it here, in the image only;
# the repository's go.mod stays unchanged.
RUN --mount=type=cache,target=/go/pkg/mod \
    go get github.com/antithesishq/antithesis-sdk-go@v0.9.0 && \
    go mod download
# CGO is required for the SDK to report to Antithesis. The build tags match the
# project's own build (Makefile go_build_pyroscope), minus embedassets: the UI
# isn't needed. Put tags in GOFLAGS so the toolexec sees them.
ENV CGO_ENABLED=1 GOFLAGS=-tags=netgo,disable_grpc_modules
# LOCAL_COVERAGE=1 builds for the local loop instead: Go's own coverage, read
# with `go tool covdata`. It skips the toolexec, which stops Go from writing
# coverage counters; the server's code has no assertions to catalog.
ARG LOCAL_COVERAGE=
RUN --mount=type=cache,target=/go/pkg/mod \
    if [ -n "$LOCAL_COVERAGE" ]; then \
      go build -cover -covermode=atomic -coverpkg=github.com/grafana/pyroscope/v2/... \
        -o /out/pyroscope ./cmd/pyroscope; \
    else \
      go build -toolexec=antithesis-go-toolexec -o /out/pyroscope ./cmd/pyroscope && \
      n="$(go tool nm /out/pyroscope | grep -c 'voidstarHandler).init_coverage')" && \
      echo "instrumentation check: $n init_coverage symbols" && test "$n" -gt 0; \
    fi

FROM debian:trixie-slim
RUN apt-get update && \
    apt-get install -y --no-install-recommends ca-certificates curl jq procps && \
    rm -rf /var/lib/apt/lists/*
COPY --from=build /out/pyroscope /usr/bin/pyroscope
COPY --from=build /symbols /symbols
RUN mkdir -p /var/lib/pyroscope /bucket
EXPOSE 4040 9095 9099 7946
ENTRYPOINT ["/usr/bin/pyroscope"]
