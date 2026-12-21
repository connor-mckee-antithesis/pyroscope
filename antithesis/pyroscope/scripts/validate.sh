#!/usr/bin/env bash
# Checks the config: the fault-exclusion regex, then snouty validate.
set -euo pipefail
here="$(cd "$(dirname "$0")/.." && pwd)"
source "$here/scripts/env.sh"

echo "containers excluded from faults by '$FAULT_EXCLUSIONS':"
docker compose -f "$here/config/docker-compose.yaml" config --format json |
  jq -r '.name as $p | .services | to_entries[] | .value.container_name // "\($p)-\(.key)-1"' |
  grep -E "$FAULT_EXCLUSIONS"
snouty validate "$here/config" --timeout 5m
