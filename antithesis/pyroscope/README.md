# Antithesis workload: write path and read path

Tests a Pyroscope v2 cluster: three nodes, each running `-target=all` with
`-architecture.storage=v2` (distributor, segment-writer, raft metastore,
compaction-worker, query-frontend, query-backend). All three share a
filesystem bucket on a Docker volume. Every binary is built with Antithesis
coverage instrumentation.

Two drivers come from one binary (`driver/`, Go, written with
[hegel](https://hegel.dev)). `DRIVER_MODE` picks which one runs. Each driver is
the main process of its own fault-excluded container:

| Container | Tests | What it does |
| --- | --- | --- |
| `driver-write` | write path | Pushes gzipped pprof CPU profiles (1–3 series per request, random stacks and values) to random nodes, for 2 tenants × 2 services. Also sends bursts of 4–16 concurrent pushes of one series, which fill compaction batches for one compaction key quickly, and queries the series it is still writing, with deadlines from 20 ms to 5 s, so queries race compaction and are sometimes cancelled mid-read (results unchecked). For each series, it records the sample total of every push that Pyroscope acknowledged. |
| `driver-read` | read path | Before setup complete, it seeds a fixed set of profiles in 2 tenants and waits until every node returns them. It then runs `SelectMergeStacktraces` (with and without `max_nodes`), `SelectSeries` (several steps) and `LabelValues` on random nodes. |

## Properties

Write driver:

| Property | Type | Checks |
| --- | --- | --- |
| `acknowledged pushes are queryable once faults stop` | Always | A quiescent check, run with faults paused. It waits up to 120 s, then asserts that each series' queried total is at least the total of its acknowledged pushes. v2 acknowledges a push only after the segment is in the bucket and its metadata is in the metastore (or in its DLQ). |
| `valid pushes are never rejected as invalid` | Always | No well-formed push returns `InvalidArgument`. |
| `a push succeeds on a node after a push to it failed` | Sometimes | Exploration. It steers toward faults and recovery. |

Read driver:

| Property | Type | Checks |
| --- | --- | --- |
| `queries return exactly the seeded totals` | Always | Every successful flame graph or series query returns exactly the seeded total for its selector. A query that fails is fine; a result with missing or double-counted data (for example across compaction) is not. |
| `queries never return another tenant's data` | Always | `LabelValues(service_name)` for a tenant lists only that tenant's services. |
| `a query succeeds on a node after a query to it failed` | Sometimes | Exploration. |

Each driver also has a `the {write,read} workload starts` reachability marker.

## Layout

- `config/docker-compose.yaml`: the `--config` directory.
- `pyroscope/Dockerfile`: the instrumented server. Its build context is the repo
  root. It adds the SDK requirement to `go.mod` inside the image only.
- `driver/`: the driver source, its Dockerfile (context: repo root) and the test
  template. Both driver containers carry `main/first_start_workload`, and
  Antithesis runs one of them per timeline. It touches `/workload/active` on a
  volume both drivers share, which starts both drivers.
- `local/docker-compose.coverage.yaml`: overrides for the local loop.
- `scripts/`: `build.sh [--coverage]`, `validate.sh`, `local-run.sh [secs]`,
  `launch.sh <compute-hours>`.

## Running

```bash
cd antithesis/pyroscope
scripts/build.sh --coverage     # instrumented images, plus a Go-coverage server image
scripts/validate.sh             # fault-exclusion check + snouty validate
scripts/local-run.sh 300        # local loop; results in local/runs/<timestamp>/
scripts/launch.sh 12            # needs `snouty login`; standard tier, high_availability faults
```

`local-run.sh` stops the drivers first, then the nodes one at a time, because
Go writes coverage counters only when a node exits cleanly.

The nodes run with `-log.level=warn`: at `info`, every query logs four or five
lines, which put a run at ~5x the platform's recommended log output.

Runs use the `basic_test` launcher with `--fault-tolerance high_availability`
and `--fault-exclusions '^driver-(write|read)$'`.

## Status

- Built and checked locally: both binaries pass the instrumentation check, and
  `snouty validate` passes (setup completes in about 10 s). A 5-minute local
  run made about 960 pushes and about 70,000 queries. Every guarantee assertion
  passes. The two `Sometimes` assertions stay unmet, which is expected without
  faults. With each condition deliberately broken, all four guarantee
  assertions fail.
- Not yet run on Antithesis: snouty had no tenant or credentials when this was
  written.

## Known findings

- **Shutdown hang when nodes stop together.** With `docker compose stop` on all
  three nodes at once, two of them stopped every module within about 3 s of
  SIGTERM, but never finished stopping the `server` module (`Pyroscope stopped`
  never logs). They were killed at the 30 s timeout. Stopped one at a time, each
  node exits cleanly. This is a possible Pyroscope bug in graceful shutdown
  after the metastore loses quorum. The workload doesn't depend on it.

## Not covered (candidates for later)

`SelectHeatmap`, `LabelNames`, `SelectMergeProfile` (pprof export), `Series`,
span or trace selectors, OTLP/`/ingest` push formats, `async-ingest`, and the
v1 ingester path.
