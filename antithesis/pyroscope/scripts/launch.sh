#!/usr/bin/env bash
# Builds, validates and launches a run on $LAUNCHER (see env.sh).
# Usage: scripts/launch.sh <max-compute-hours> [extra snouty launch args...]
# Check the compute budget before choosing the hours.
set -euo pipefail
here="$(cd "$(dirname "$0")/.." && pwd)"
root="$(cd "$here/../.." && pwd)"
source "$here/scripts/env.sh"
hours="${1:?usage: launch.sh <max-compute-hours> [snouty args...]}"
shift

"$here/scripts/build.sh"
"$here/scripts/validate.sh"

plugin_version="$(sed -n 's/^Plugin version: `\(.*\)`/\1/p' "$HOME/.claude/skills/antithesis/SKILL.md" 2>/dev/null || true)"
snouty launch --launcher "$LAUNCHER" --config "$here/config" \
  --test-name pyroscope-write-read \
  --max-compute-hours "$hours" \
  --fault-tolerance "$FAULT_TOLERANCE" \
  --fault-exclusions "$FAULT_EXCLUSIONS" \
  --param attrs.workload=pyroscope-write-read \
  --param attrs.workload_version="$WORKLOAD_VERSION" \
  --param attrs.sut_commit="$(git -C "$root" rev-parse --short HEAD)" \
  ${plugin_version:+--param attrs.plugin_version="$plugin_version"} \
  "$@"
