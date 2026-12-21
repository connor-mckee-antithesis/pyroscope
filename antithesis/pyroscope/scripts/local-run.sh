#!/usr/bin/env bash
# The local loop: starts the coverage build, starts the drivers, lets the
# workload run, then collects SDK output, logs and coverage into a fresh
# directory under antithesis/pyroscope/local/runs/.
# Usage: scripts/local-run.sh [seconds-to-run, default 300]
# Build first with scripts/build.sh --coverage.
set -euo pipefail
here="$(cd "$(dirname "$0")/.." && pwd)"
secs="${1:-300}"
out="$here/local/runs/$(date +%Y%m%d-%H%M%S)"
mkdir -p "$out"
export COMPOSE_FILE="$here/config/docker-compose.yaml:$here/local/docker-compose.coverage.yaml"
export COMPOSE_PROJECT_NAME=pyroscope-antithesis-local

docker compose down -v --remove-orphans
docker compose up -d
for d in driver-write driver-read; do
  # Nothing runs test commands locally; run the first command by hand.
  docker compose exec -T "$d" /opt/antithesis/test/v1/main/first_start_workload
done
echo "waiting for setup complete..."
timeout 600 sh -c 'until docker compose exec -T driver-read grep -qs antithesis_setup /tmp/sdk.jsonl; do sleep 5; done'
echo "setup complete; running for ${secs}s"
sleep "$secs"

for d in driver-write driver-read; do
  docker compose cp "$d:/tmp/sdk.jsonl" "$out/sdk-$d.jsonl" || true
done
for c in pyro1 pyro2 pyro3; do
  docker compose exec -T "$c" curl -sf http://localhost:4040/ready >/dev/null && echo "$c ready" || echo "$c NOT ready"
done
docker compose logs --no-color > "$out/compose.log" 2>&1
docker compose stop -t 10 driver-write driver-read
# Go writes coverage counters only when a node exits cleanly. Stop the nodes one
# at a time; a node that hangs in shutdown is killed after 60s and loses its
# counters (see README, "Known findings").
for c in pyro1 pyro2 pyro3; do docker compose stop -t 60 "$c"; done
docker compose ps -a --format '{{.Name}} {{.Status}}'
# Copy the nodes' coverage counters out of the volume.
docker run --rm -v pyroscope-antithesis-local_coverage:/coverage -v "$out:/out" debian:trixie-slim \
  cp -r /coverage /out/coverage

echo "assertions that would fail in a run:"
jq -rs '[.[].antithesis_assert // empty] | group_by(.message)[]
  | select(if .[0].assert_type == "sometimes" then any(.hit and .condition) | not
           else any(.hit and (.condition | not)) or (.[0].must_hit and (any(.hit) | not)) end)
  | "\(.[0].display_type)\t\(.[0].message)"' "$out"/sdk-*.jsonl
echo "results in $out"
