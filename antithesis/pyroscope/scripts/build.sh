#!/usr/bin/env bash
# Builds the instrumented Pyroscope image and the driver image.
# Usage: scripts/build.sh [--coverage]
#   --coverage also builds pyroscope-antithesis:coverage, for the local loop.
set -euo pipefail
here="$(cd "$(dirname "$0")/.." && pwd)"
root="$(cd "$here/../.." && pwd)"
export DOCKER_BUILDKIT=1

docker build -f "$here/pyroscope/Dockerfile" -t pyroscope-antithesis:latest "$root"
docker build -f "$here/driver/Dockerfile" -t pyroscope-antithesis-driver:latest "$root"
if [[ "${1:-}" == "--coverage" ]]; then
  docker build -f "$here/pyroscope/Dockerfile" --build-arg LOCAL_COVERAGE=1 \
    -t pyroscope-antithesis:coverage "$root"
fi
