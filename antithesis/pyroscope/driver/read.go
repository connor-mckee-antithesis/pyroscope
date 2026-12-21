package main

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/antithesishq/antithesis-sdk-go/assert"
	"github.com/antithesishq/antithesis-sdk-go/lifecycle"
	"hegel.dev/go/hegel"
)

// The read driver seeds a fixed set of profiles in two tenants before setup
// complete, then queries them on random nodes with several query APIs. The
// data never changes after setup, so every successful query has one right
// answer.

type seedService struct {
	tenant  string
	service string
	// profiles is how many profiles the service gets; profile i has
	// seedValue(serviceIndex, i) spread over its stacks.
	profiles int
}

var seedServices = []seedService{
	{tenant: "read-1", service: "read-a", profiles: 5},
	{tenant: "read-1", service: "read-b", profiles: 3},
	{tenant: "read-2", service: "read-c", profiles: 4},
}

var readTenants = []string{"read-1", "read-2"}

var seedStacks = []stack{
	{"serve", "router", "main"},
	{"query", "router", "main"},
	{"marshal", "query", "router", "main"},
	{"gc"},
}

// seedProfile returns the stacks and values of the i-th profile of the s-th
// seed service. It's deterministic: nothing before setup complete may draw
// randomness.
func seedProfile(s, i int) profileSeries {
	svc := seedServices[s]
	ps := profileSeries{service: svc.service}
	for j, st := range seedStacks {
		ps.stacks = append(ps.stacks, st)
		ps.values = append(ps.values, int64((s+1)*1_000_000+(i+1)*1_000+(j+1)))
	}
	return ps
}

// readQuery is a selector with the total the seeded data gives it.
type readQuery struct {
	tenant   string
	selector string
	total    int64
}

func seedQueries() []readQuery {
	perService := map[string]int64{}
	perTenant := map[string]int64{}
	for s, svc := range seedServices {
		for i := range svc.profiles {
			t := seedProfile(s, i).total()
			perService[svc.service] += t
			perTenant[svc.tenant] += t
		}
	}
	var qs []readQuery
	for _, svc := range seedServices {
		qs = append(qs, readQuery{svc.tenant, fmt.Sprintf(`{service_name=%q}`, svc.service), perService[svc.service]})
	}
	for _, t := range readTenants {
		qs = append(qs, readQuery{t, `{service_name=~"read-.+"}`, perTenant[t]})
	}
	return qs
}

func tenantServices(tenant string) []string {
	var out []string
	for _, s := range seedServices {
		if s.tenant == tenant {
			out = append(out, s.service)
		}
	}
	return out
}

type readMachine struct {
	nodes    []*node
	queries  []readQuery
	failures *failureFlags
	stats    *stats
}

func runRead() {
	nodes := nodesFromEnv()
	ctx := context.Background()
	if err := waitAllReady(ctx, nodes); err != nil {
		log.Fatalf("waiting for nodes: %v", err)
	}
	seed(ctx, nodes)
	queries := seedQueries()
	waitSeedQueryable(ctx, nodes, queries)

	lifecycle.SetupComplete(map[string]any{"seed_queries": len(queries)})
	log.Printf("setup complete")
	waitWorkloadActive()
	assert.Reachable("the read workload starts", nil)
	st := newStats()

	hegel.Workload(func(tc hegel.TestCase) {
		m := &readMachine{nodes: nodes, queries: queries, failures: newFailureFlags(), stats: st}
		hegel.RunStateful(tc, m, statefulOptions()...)
	}, workloadOptions()...)
}

// seed pushes every seed profile once. A push that fails is retried; if a
// failed attempt had landed after all, waitSeedQueryable sees the excess and
// stops the driver, since the expected totals would be wrong.
func seed(ctx context.Context, nodes []*node) {
	wl := &waitLogger{what: "seed pushes"}
	attempt := 0
	for s, svc := range seedServices {
		for i := range svc.profiles {
			ps := seedProfile(s, i)
			for {
				n := nodes[attempt%len(nodes)]
				attempt++
				err := n.doPush(ctx, svc.tenant, pushRequest([]profileSeries{ps}))
				if err == nil {
					break
				}
				wl.report(fmt.Sprintf("push %s/%s #%d to %s: %v", svc.tenant, svc.service, i, n.name, err))
				time.Sleep(500 * time.Millisecond)
			}
		}
	}
	wl.report("done")
}

// waitSeedQueryable blocks until every node returns the seeded total for every
// query.
func waitSeedQueryable(ctx context.Context, nodes []*node, queries []readQuery) {
	wl := &waitLogger{what: "seed data queryable on every node"}
	for {
		var pending []string
		for _, n := range nodes {
			for _, q := range queries {
				got, err := n.mergeTotal(ctx, q.tenant, q.selector, nil)
				switch {
				case err != nil:
					pending = append(pending, fmt.Sprintf("%s %s %s: %v", n.name, q.tenant, q.selector, err))
				case got > q.total:
					log.Fatalf("seed data over-counted on %s for %s %s: got %d, want %d; a retried seed push must have landed twice",
						n.name, q.tenant, q.selector, got, q.total)
				case got < q.total:
					pending = append(pending, fmt.Sprintf("%s %s %s: %d/%d", n.name, q.tenant, q.selector, got, q.total))
				}
			}
		}
		if len(pending) == 0 {
			wl.report("ok")
			return
		}
		wl.report(strings.Join(pending, "; "))
		time.Sleep(500 * time.Millisecond)
	}
}

func (m *readMachine) pick(tc hegel.TestCase) (*node, readQuery) {
	n := m.nodes[hegel.Draw(tc, hegel.Integers(0, len(m.nodes)-1))]
	q := m.queries[hegel.Draw(tc, hegel.Integers(0, len(m.queries)-1))]
	return n, q
}

func (m *readMachine) outcome(action string, n *node, err error) {
	m.stats.add(action, err)
	recovered := m.failures.record(n.name, err == nil)
	if err == nil {
		assert.Sometimes(recovered, "a query succeeds on a node after a query to it failed",
			map[string]any{"node": n.name})
	}
}

// RuleSelectMergeStacktraces reads a flame graph, the query behind
// Pyroscope's main UI view.
func (m *readMachine) RuleSelectMergeStacktraces(tc hegel.TestCase) {
	n, q := m.pick(tc)
	var maxNodes *int64
	if hegel.Draw(tc, hegel.Booleans()) {
		v := hegel.Draw(tc, hegel.Integers(int64(1), int64(16)))
		maxNodes = &v
	}
	got, err := n.mergeTotal(context.Background(), q.tenant, q.selector, maxNodes)
	m.outcome("merge", n, err)
	if err != nil {
		return
	}
	assert.Always(got == q.total, "queries return exactly the seeded totals", map[string]any{
		"api": "SelectMergeStacktraces", "node": n.name, "tenant": q.tenant, "selector": q.selector,
		"max_nodes": maxNodes, "got": got, "want": q.total,
	})
}

// RuleSelectSeries reads a time series and sums its points.
func (m *readMachine) RuleSelectSeries(tc hegel.TestCase) {
	n, q := m.pick(tc)
	step := hegel.Draw(tc, hegel.SampledFrom([]float64{15, 60, 3600}))
	got, err := n.seriesTotal(context.Background(), q.tenant, q.selector, step)
	m.outcome("series", n, err)
	if err != nil {
		return
	}
	assert.Always(got == float64(q.total), "queries return exactly the seeded totals", map[string]any{
		"api": "SelectSeries", "node": n.name, "tenant": q.tenant, "selector": q.selector,
		"step": step, "got": got, "want": q.total,
	})
}

// RuleLabelValues lists a tenant's services, which must all be its own.
func (m *readMachine) RuleLabelValues(tc hegel.TestCase) {
	n := m.nodes[hegel.Draw(tc, hegel.Integers(0, len(m.nodes)-1))]
	tenant := hegel.Draw(tc, hegel.SampledFrom(readTenants))
	got, err := n.labelValues(context.Background(), tenant, "service_name")
	m.outcome("label_values", n, err)
	if err != nil {
		return
	}
	own := tenantServices(tenant)
	var foreign []string
	for _, v := range got {
		if !slices.Contains(own, v) {
			foreign = append(foreign, v)
		}
	}
	assert.Always(len(foreign) == 0, "queries never return another tenant's data", map[string]any{
		"node": n.name, "tenant": tenant, "got": got, "own": own, "foreign": foreign,
	})
}
