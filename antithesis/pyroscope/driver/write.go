package main

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"connectrpc.com/connect"
	"github.com/antithesishq/antithesis-sdk-go/assert"
	"hegel.dev/go/hegel"
)

// The write driver pushes CPU profiles to random nodes, and records, per
// series, the sample total of every push Pyroscope acknowledged. Its quiescent
// check asserts that each series' queried total covers what was acknowledged.

var (
	writeTenants  = []string{"write-1", "write-2"}
	writeServices = []string{"writer-a", "writer-b"}
	writeFuncs    = []string{"main", "handle", "parse", "encode", "compress", "flush", "gc", "syscall"}
)

// durabilityDeadline bounds how long the quiescent check waits, with faults
// paused, for every acknowledged push to be queryable. It covers raft
// re-election, ring heartbeats and the metastore's DLQ recovery.
const durabilityDeadline = 120 * time.Second

type seriesKey struct{ tenant, service string }

type writeMachine struct {
	nodes    []*node
	failures *failureFlags
	stats    *stats

	mu sync.Mutex
	// acked is the sample total of acknowledged pushes, per series.
	acked map[seriesKey]int64
	// pushes counts acknowledged pushes per series, for the details.
	pushes map[seriesKey]int
	// unknown counts pushes whose outcome is unknown, per series.
	unknown map[seriesKey]int
}

func runWrite() {
	nodes := nodesFromEnv()
	// The read driver reports setup complete once the cluster serves its
	// seeded data; this driver only needs the nodes up before it starts.
	if err := waitAllReady(context.Background(), nodes); err != nil {
		log.Fatalf("waiting for nodes: %v", err)
	}
	waitWorkloadActive()
	assert.Reachable("the write workload starts", nil)
	st := newStats()

	hegel.Workload(func(tc hegel.TestCase) {
		m := &writeMachine{
			nodes:    nodes,
			failures: newFailureFlags(),
			stats:    st,
			acked:    map[seriesKey]int64{},
			pushes:   map[seriesKey]int{},
			unknown:  map[seriesKey]int{},
		}
		hegel.RunStateful(tc, m, statefulOptions("InvariantAcknowledgedPushesQueryable")...)
	}, workloadOptions()...)
}

// RulePush sends one push request with one to three profiles of one tenant.
func (m *writeMachine) RulePush(tc hegel.TestCase) {
	n := m.nodes[hegel.Draw(tc, hegel.Integers(0, len(m.nodes)-1))]
	tenant := hegel.Draw(tc, hegel.SampledFrom(writeTenants))
	count := hegel.Draw(tc, hegel.Integers(1, 3))
	series := make([]profileSeries, 0, count)
	for range count {
		series = append(series, drawSeries(tc, hegel.Draw(tc, hegel.SampledFrom(writeServices))))
	}
	m.push(n, tenant, series)
}

// RulePushBurst sends many pushes of one series at once, to random nodes. A
// steady stream into one tenant and series lands on the same shard, so its
// blocks fill compaction batches quickly. Bursts between quieter stretches
// leave both age-forced partial batches and full ones behind the same
// compaction key, which is the backlog the compaction planner has to split.
func (m *writeMachine) RulePushBurst(tc hegel.TestCase) {
	tenant := hegel.Draw(tc, hegel.SampledFrom(writeTenants))
	service := hegel.Draw(tc, hegel.SampledFrom(writeServices))
	size := hegel.Draw(tc, hegel.Integers(4, 16))
	type push struct {
		n      *node
		series []profileSeries
	}
	pushes := make([]push, 0, size)
	for range size {
		pushes = append(pushes, push{
			n:      m.nodes[hegel.Draw(tc, hegel.Integers(0, len(m.nodes)-1))],
			series: []profileSeries{drawSeries(tc, service)},
		})
	}
	var wg sync.WaitGroup
	for _, p := range pushes {
		wg.Go(func() { m.push(p.n, tenant, p.series) })
	}
	wg.Wait()
}

// RuleQueryLive queries a series the write driver is still pushing, on a
// random node, while faults run. Its data is still being written, compacted
// and replaced, so the query races block replacement in the bucket. A short
// deadline cancels some queries partway through reading a block. Results are
// not checked: the series changes under the query. The quiescent check asserts
// what was acknowledged.
func (m *writeMachine) RuleQueryLive(tc hegel.TestCase) {
	n := m.nodes[hegel.Draw(tc, hegel.Integers(0, len(m.nodes)-1))]
	tenant := hegel.Draw(tc, hegel.SampledFrom(writeTenants))
	service := hegel.Draw(tc, hegel.SampledFrom(writeServices))
	timeout := hegel.Draw(tc, hegel.SampledFrom(liveQueryTimeouts))
	selector := fmt.Sprintf(`{service_name=%q}`, service)

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var err error
	if hegel.Draw(tc, hegel.Booleans()) {
		_, err = n.mergeTotal(ctx, tenant, selector, nil)
		m.stats.add("live_merge", err)
	} else {
		step := hegel.Draw(tc, hegel.SampledFrom([]float64{15, 60, 3600}))
		_, err = n.seriesTotal(ctx, tenant, selector, step)
		m.stats.add("live_series", err)
	}
}

// liveQueryTimeouts mixes deadlines short enough to cancel a query while it
// reads blocks with the full query timeout.
var liveQueryTimeouts = []time.Duration{
	20 * time.Millisecond, 100 * time.Millisecond, 500 * time.Millisecond, queryTimeout,
}

// drawSeries draws one profile of a service: one to four random stacks.
func drawSeries(tc hegel.TestCase, service string) profileSeries {
	s := profileSeries{service: service}
	samples := hegel.Draw(tc, hegel.Integers(1, 4))
	for range samples {
		depth := hegel.Draw(tc, hegel.Integers(1, 4))
		st := stack{}
		for range depth {
			st = append(st, hegel.Draw(tc, hegel.SampledFrom(writeFuncs)))
		}
		s.stacks = append(s.stacks, st)
		s.values = append(s.values, hegel.Draw(tc, hegel.Integers(int64(1), int64(1_000_000))))
	}
	return s
}

// push sends one push request, checks its outcome, and records what it
// acknowledged. It is safe to call concurrently.
func (m *writeMachine) push(n *node, tenant string, series []profileSeries) {
	err := n.doPush(context.Background(), tenant, pushRequest(series))
	code := errCode(err)
	m.stats.add("push", err)

	assert.Always(code != connect.CodeInvalidArgument.String(),
		"valid pushes are never rejected as invalid",
		map[string]any{"node": n.name, "tenant": tenant, "error": fmt.Sprint(err)})

	recovered := m.failures.record(n.name, err == nil)
	if err == nil {
		assert.Sometimes(recovered, "a push succeeds on a node after a push to it failed",
			map[string]any{"node": n.name})
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range series {
		k := seriesKey{tenant, s.service}
		if err == nil {
			m.acked[k] += s.total()
			m.pushes[k]++
		} else {
			// The push may still land, now or later; it never lowers the
			// total the check expects.
			m.unknown[k]++
		}
	}
}

// InvariantAcknowledgedPushesQueryable runs with faults paused. It waits, up to
// durabilityDeadline, until every series' queried total is at least the total
// of its acknowledged pushes, then asserts it.
func (m *writeMachine) InvariantAcknowledgedPushesQueryable(tc hegel.TestCase) {
	m.mu.Lock()
	expected := make(map[seriesKey]int64, len(m.acked))
	for k, v := range m.acked {
		expected[k] = v
	}
	m.mu.Unlock()
	if len(expected) == 0 {
		return
	}
	log.Printf("quiescent check: acknowledged pushes queryable: starting, %d series", len(expected))

	ctx, cancel := context.WithTimeout(context.Background(), durabilityDeadline)
	defer cancel()
	attempt := 0
	for k, want := range expected {
		selector := fmt.Sprintf(`{service_name=%q}`, k.service)
		var got int64 = -1
		var lastErr error
		for {
			n := m.nodes[attempt%len(m.nodes)]
			attempt++
			total, err := n.mergeTotal(ctx, k.tenant, selector, nil)
			if err == nil {
				got, lastErr = total, nil
				if got >= want {
					break
				}
			} else {
				lastErr = err
			}
			if ctx.Err() != nil {
				break
			}
			time.Sleep(time.Second)
		}
		m.mu.Lock()
		details := map[string]any{
			"tenant":            k.tenant,
			"service":           k.service,
			"acknowledged":      want,
			"queried":           got,
			"acked_pushes":      m.pushes[k],
			"unknown_pushes":    m.unknown[k],
			"last_query_error":  fmt.Sprint(lastErr),
			"deadline_exceeded": ctx.Err() != nil,
		}
		m.mu.Unlock()
		assert.Always(got >= want, "acknowledged pushes are queryable once faults stop", details)
		if got < want {
			log.Printf("quiescent check: %s/%s queried %d < acknowledged %d (err %v)", k.tenant, k.service, got, want, lastErr)
		}
	}
	log.Printf("quiescent check: acknowledged pushes queryable: done")
}
