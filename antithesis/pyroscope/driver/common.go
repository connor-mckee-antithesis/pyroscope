package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	profilev1 "github.com/grafana/pyroscope/api/gen/proto/go/google/v1"
	pushv1 "github.com/grafana/pyroscope/api/gen/proto/go/push/v1"
	"github.com/grafana/pyroscope/api/gen/proto/go/push/v1/pushv1connect"
	querierv1 "github.com/grafana/pyroscope/api/gen/proto/go/querier/v1"
	"github.com/grafana/pyroscope/api/gen/proto/go/querier/v1/querierv1connect"
	typesv1 "github.com/grafana/pyroscope/api/gen/proto/go/types/v1"
)

const (
	// The only profile type the workload writes and reads.
	profileName   = "process_cpu"
	profileTypeID = "process_cpu:cpu:nanoseconds:cpu:nanoseconds"

	tenantHeader = "X-Scope-OrgID"

	pushTimeout  = 8 * time.Second
	queryTimeout = 5 * time.Second
)

// node is one Pyroscope instance. Every instance runs -target=all, so each
// one serves pushes and queries.
type node struct {
	name    string
	baseURL string
	push    pushv1connect.PusherServiceClient
	query   querierv1connect.QuerierServiceClient
}

func newNodes(urls []string) []*node {
	httpClient := &http.Client{Transport: &http.Transport{
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     30 * time.Second,
	}}
	nodes := make([]*node, 0, len(urls))
	for _, u := range urls {
		u = strings.TrimRight(strings.TrimSpace(u), "/")
		name := strings.TrimPrefix(strings.TrimPrefix(u, "http://"), "https://")
		if i := strings.IndexByte(name, ':'); i >= 0 {
			name = name[:i]
		}
		nodes = append(nodes, &node{
			name:    name,
			baseURL: u,
			push:    pushv1connect.NewPusherServiceClient(httpClient, u, connect.WithSendGzip()),
			query:   querierv1connect.NewQuerierServiceClient(httpClient, u),
		})
	}
	return nodes
}

func nodesFromEnv() []*node {
	raw := os.Getenv("PYROSCOPE_URLS")
	if raw == "" {
		log.Fatal("PYROSCOPE_URLS is not set")
	}
	return newNodes(strings.Split(raw, ","))
}

// ready reports whether the node's /ready endpoint answers 200.
func (n *node) ready(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, n.baseURL+"/ready", nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("/ready returned %d", resp.StatusCode)
	}
	return nil
}

// waitLogger prints what a wait is waiting for, only when that changes.
type waitLogger struct {
	what string
	last string
}

func (w *waitLogger) report(status string) {
	if status != w.last {
		log.Printf("waiting for %s: %s", w.what, status)
		w.last = status
	}
}

// waitAllReady blocks until every node answers /ready, or the context ends.
func waitAllReady(ctx context.Context, nodes []*node) error {
	wl := &waitLogger{what: "all nodes ready"}
	for {
		var notReady []string
		for _, n := range nodes {
			if err := n.ready(ctx); err != nil {
				notReady = append(notReady, fmt.Sprintf("%s (%v)", n.name, err))
			}
		}
		if len(notReady) == 0 {
			wl.report("ok")
			return nil
		}
		wl.report("not ready: " + strings.Join(notReady, ", "))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// waitWorkloadActive blocks until the first_ test command creates the marker.
func waitWorkloadActive() {
	path := os.Getenv("WORKLOAD_ACTIVE_FILE")
	if path == "" {
		path = "/workload/active"
	}
	log.Printf("waiting for %s", path)
	for {
		if _, err := os.Stat(path); err == nil {
			log.Printf("%s exists, starting the workload", path)
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// stack is the function names of one call stack, leaf first.
type stack []string

// buildProfile returns a gzipped pprof CPU profile with one sample per stack.
// TimeNanos stays 0, so the distributor stamps it with its own clock.
func buildProfile(stacks []stack, values []int64) []byte {
	p := &profilev1.Profile{
		StringTable: []string{""},
		Period:      10_000_000,
	}
	strIdx := map[string]int64{"": 0}
	str := func(s string) int64 {
		if i, ok := strIdx[s]; ok {
			return i
		}
		i := int64(len(p.StringTable))
		p.StringTable = append(p.StringTable, s)
		strIdx[s] = i
		return i
	}
	p.SampleType = []*profilev1.ValueType{{Type: str("cpu"), Unit: str("nanoseconds")}}
	p.PeriodType = &profilev1.ValueType{Type: str("cpu"), Unit: str("nanoseconds")}

	locIdx := map[string]uint64{}
	loc := func(fn string) uint64 {
		if id, ok := locIdx[fn]; ok {
			return id
		}
		id := uint64(len(p.Location) + 1)
		p.Function = append(p.Function, &profilev1.Function{Id: id, Name: str(fn), SystemName: str(fn), Filename: str("workload.go")})
		p.Location = append(p.Location, &profilev1.Location{Id: id, Line: []*profilev1.Line{{FunctionId: id, Line: int64(id)}}})
		locIdx[fn] = id
		return id
	}
	for i, s := range stacks {
		ids := make([]uint64, 0, len(s))
		for _, fn := range s {
			ids = append(ids, loc(fn))
		}
		p.Sample = append(p.Sample, &profilev1.Sample{LocationId: ids, Value: []int64{values[i]}})
	}
	raw, err := proto.Marshal(p)
	if err != nil {
		panic(err) // a static message always marshals
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write(raw)
	_ = zw.Close()
	return buf.Bytes()
}

// profileSeries is one profile pushed for one service.
type profileSeries struct {
	service string
	stacks  []stack
	values  []int64
	extra   []*typesv1.LabelPair
}

func (s profileSeries) total() int64 {
	var t int64
	for _, v := range s.values {
		t += v
	}
	return t
}

func pushRequest(series []profileSeries) *pushv1.PushRequest {
	req := &pushv1.PushRequest{}
	for _, s := range series {
		labels := []*typesv1.LabelPair{
			{Name: "__name__", Value: profileName},
			{Name: "service_name", Value: s.service},
		}
		labels = append(labels, s.extra...)
		req.Series = append(req.Series, &pushv1.RawProfileSeries{
			Labels:  labels,
			Samples: []*pushv1.RawSample{{RawProfile: buildProfile(s.stacks, s.values)}},
		})
	}
	return req
}

func (n *node) doPush(ctx context.Context, tenant string, req *pushv1.PushRequest) error {
	ctx, cancel := context.WithTimeout(ctx, pushTimeout)
	defer cancel()
	r := connect.NewRequest(req)
	r.Header().Set(tenantHeader, tenant)
	_, err := n.push.Push(ctx, r)
	return err
}

// queryWindow is the time range every query uses. It stays under the 24h
// default -querier.max-query-length, and is wide enough to tolerate clock
// jitter between containers.
func queryWindow() (start, end int64) {
	now := time.Now()
	return now.Add(-12 * time.Hour).UnixMilli(), now.Add(11 * time.Hour).UnixMilli()
}

// mergeTotal returns the flame graph total for a selector.
func (n *node) mergeTotal(ctx context.Context, tenant, selector string, maxNodes *int64) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	start, end := queryWindow()
	r := connect.NewRequest(&querierv1.SelectMergeStacktracesRequest{
		ProfileTypeID: profileTypeID,
		LabelSelector: selector,
		Start:         start,
		End:           end,
		MaxNodes:      maxNodes,
	})
	r.Header().Set(tenantHeader, tenant)
	resp, err := n.query.SelectMergeStacktraces(ctx, r)
	if err != nil {
		return 0, err
	}
	if resp.Msg.Flamegraph == nil {
		return 0, nil
	}
	return resp.Msg.Flamegraph.Total, nil
}

// seriesTotal returns the sum of every point of SelectSeries for a selector.
func (n *node) seriesTotal(ctx context.Context, tenant, selector string, step float64) (float64, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	start, end := queryWindow()
	agg := typesv1.TimeSeriesAggregationType_TIME_SERIES_AGGREGATION_TYPE_SUM
	r := connect.NewRequest(&querierv1.SelectSeriesRequest{
		ProfileTypeID: profileTypeID,
		LabelSelector: selector,
		Start:         start,
		End:           end,
		Step:          step,
		Aggregation:   &agg,
	})
	r.Header().Set(tenantHeader, tenant)
	resp, err := n.query.SelectSeries(ctx, r)
	if err != nil {
		return 0, err
	}
	var total float64
	for _, s := range resp.Msg.Series {
		for _, p := range s.Points {
			total += p.Value
		}
	}
	return total, nil
}

// labelValues returns the values of a label for a tenant.
func (n *node) labelValues(ctx context.Context, tenant, name string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	start, end := queryWindow()
	r := connect.NewRequest(&typesv1.LabelValuesRequest{
		Name:     name,
		Matchers: []string{fmt.Sprintf(`{__profile_type__=%q}`, profileTypeID)},
		Start:    start,
		End:      end,
	})
	r.Header().Set(tenantHeader, tenant)
	resp, err := n.query.LabelValues(ctx, r)
	if err != nil {
		return nil, err
	}
	return resp.Msg.Names, nil
}

func errCode(err error) string {
	if err == nil {
		return "ok"
	}
	var ce *connect.Error
	if errors.As(err, &ce) {
		return ce.Code().String()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "deadline_exceeded"
	}
	return "transport"
}

// failureFlags remembers, per node, whether a request to it failed since the
// last one that succeeded.
type failureFlags struct {
	mu     sync.Mutex
	failed map[string]bool
}

func newFailureFlags() *failureFlags { return &failureFlags{failed: map[string]bool{}} }

// record notes an outcome and returns whether the node had failed before this
// success.
func (f *failureFlags) record(node string, ok bool) (recovered bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !ok {
		f.failed[node] = true
		return false
	}
	recovered = f.failed[node]
	f.failed[node] = false
	return recovered
}

// stats counts request outcomes by "action/code", and logs them every 30s, so a
// run's logs show what the driver did.
type stats struct {
	mu     sync.Mutex
	counts map[string]int
}

func newStats() *stats {
	s := &stats{counts: map[string]int{}}
	go func() {
		for range time.Tick(30 * time.Second) {
			s.mu.Lock()
			line := fmt.Sprint(s.counts)
			s.mu.Unlock()
			log.Printf("stats: %s", line)
		}
	}()
	return s
}

func (s *stats) add(action string, err error) {
	s.mu.Lock()
	s.counts[action+"/"+errCode(err)]++
	s.mu.Unlock()
}
