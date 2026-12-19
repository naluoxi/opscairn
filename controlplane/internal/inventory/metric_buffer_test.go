package inventory

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
)

func TestMetricAdmissionAndRetention(t *testing.T) {
	ids, err := idgen.New(1)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(nil, ids)
	stream := &metricStream{host: 1, refs: 1}
	stream.bytes = stream.baseline.size()
	store.metrics.agents = map[string]*metricStream{"one": stream}
	store.metrics.bytes = stream.bytes
	at := time.Now().UTC().Truncate(time.Minute)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err = store.AcceptMetricContext(ctx, "one", 1, Metric{}, at); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	for _, m := range []Metric{
		{CPUUsage: math.NaN()},
		{Details: &agentv1.HostDetails{System: &agentv1.SystemInfo{Hostname: "embedded\x00nul"}}},
	} {
		if err = store.AcceptMetric("one", 1, m, at); err == nil {
			t.Fatal("invalid point accepted")
		}
	}
	for i := 0; i < maxPendingPoints; i++ {
		if err = store.AcceptMetric("one", 1, Metric{Details: &agentv1.HostDetails{System: &agentv1.SystemInfo{Hostname: `literal\u0000`}}}, at); err != nil {
			t.Fatal(i, err)
		}
	}
	if err = store.AcceptMetric("one", 1, Metric{}, at); !errors.Is(err, errMetricCapacity) {
		t.Fatal("point limit", err)
	}
	if err = store.AcceptMetric("one", 1, Metric{}, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if stream.points != 1 || len(stream.queue) != 1 {
		t.Fatal("failed to evict oldest minute")
	}
	if err = store.AcceptMetric("one", 1, Metric{}, at); err == nil {
		t.Fatal("time regression")
	}
	if err = store.AcceptMetric("one", 1, Metric{}, at.Add(61*time.Second)); err != nil {
		t.Fatal(err)
	}
	store.expirePoints("one", stream, stream.queue[0], at.Add(time.Minute+time.Microsecond))
	if stream.points != 1 || !stream.queue[0].rows[0].SampledAt.Equal(at.Add(61*time.Second)) {
		t.Fatal("partial minute expiration")
	}
	store.ReleaseMetrics("one")
	if err = store.FlushMetrics(t.Context(), at.Add(6*time.Minute+2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(store.metrics.agents) != 0 || store.metrics.bytes != 0 {
		t.Fatal("expired stream retained", store.metrics.bytes)
	}
}

func TestMetricUnknownCommitAndIndependentAgents(t *testing.T) {
	dsn := os.Getenv("OPSCAIRN_TEST_DSN")
	if dsn == "" {
		t.Skip("requires temporary PostgreSQL")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid temporary PostgreSQL configuration")
	}
	admin := stdlib.OpenDB(*cfg)
	defer admin.Close()
	ids, err := idgen.New(918)
	if err != nil {
		t.Fatal(err)
	}
	schema := "metric_batch_" + fmt.Sprint(ids.NewID())
	if _, err = admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec("DROP SCHEMA " + schema + " CASCADE")
	cfg.RuntimeParams["search_path"] = schema
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	source, err := os.ReadFile("../../schema/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(source)); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO hosts(id,name) VALUES(1,'a'),(2,'b'),(3,'c');
        INSERT INTO agents(id,host_id,credential_hash) VALUES ('a',1,'hash-a'),('b',2,'hash-b'),('c',3,'hash-c');
        ALTER TABLE agent_metric_samples ADD CONSTRAINT reject_c CHECK (agent_id<>'c')`); err != nil {
		t.Fatal(err)
	}
	st := NewStore(db, ids)
	ctx := t.Context()
	start := time.Now().UTC().Truncate(time.Minute)
	for i, agent := range []string{"a", "b", "c"} {
		host := idgen.ID(i + 1)
		if err = st.PrepareMetrics(ctx, agent, host); err != nil {
			t.Fatal(err)
		}
		if err = st.AcceptHeartbeat(ctx, agent, host, start); err != nil {
			t.Fatal(err)
		}
		if agent != "b" {
			for j := range 20 {
				m := Metric{CPUUsage: float64(j), Details: &agentv1.HostDetails{Disks: []*agentv1.DiskStats{{Total: 100, Used: uint64(j)}}}}
				if err = st.AcceptMetric(agent, host, m, start.Add(time.Duration(j)*3*time.Second)); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	// Simulate a lost reply after real PostgreSQL commits, including a
	// heartbeat-only transaction. A replay must not even update the tuple.
	for _, agent := range []string{"a", "b"} {
		stream := st.metrics.agents[agent]
		b := stream.queue[0]
		if err = st.commitBatch(ctx, agent, stream.host, b); err != nil {
			t.Fatal(err)
		}
		b.uncertain = true
	}
	check := func() string {
		t.Helper()
		var versions string
		if err := db.QueryRow("SELECT string_agg(xmin::text,',' ORDER BY id) FROM agents WHERE id IN ('a','b')").Scan(&versions); err != nil {
			t.Fatal(err)
		}
		return versions
	}
	before := check()
	if err = st.FlushMetrics(ctx, start.Add(time.Minute)); err == nil {
		t.Fatal("expected failure for c")
	}
	if check() != before {
		t.Fatal("replayed confirmed transactions")
	}
	pending := st.PendingSamples(nil, start, start.Add(time.Minute))
	if len(pending) != 20 || pending[0].AgentID != "c" {
		t.Fatal("failed Agent not isolated", len(pending))
	}
	if _, err = db.Exec("ALTER TABLE agent_metric_samples DROP CONSTRAINT reject_c"); err != nil {
		t.Fatal(err)
	}
	if err = st.FlushMetrics(ctx, start.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	var count, txs int
	if err = db.QueryRow(`SELECT count(*),count(distinct xmin::text) FROM agent_metric_samples WHERE disk_mount=cpu_usage`).Scan(&count, &txs); err != nil || count != 40 || txs != 2 {
		t.Fatal(count, txs, err)
	}
}
