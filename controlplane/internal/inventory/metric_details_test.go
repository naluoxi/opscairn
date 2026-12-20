package inventory

import (
	"bytes"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/reflect/protoreflect"
)

func TestMetricDetailSnapshot(t *testing.T) {
	d := &agentv1.HostDetails{
		System: &agentv1.SystemInfo{Hostname: `literal\u0000`},
		Networks: []*agentv1.NetworkStats{{
			Name: "eth0", BytesRecv: math.MaxUint64, Addresses: []string{"192.0.2.1"},
		}},
		TcpConnectionCount: new(uint32),
	}
	d.ProtoReflect().SetUnknown([]byte{0x78, 0}) // additive field from a newer Agent
	want, err := (protojson.MarshalOptions{UseProtoNames: true}).Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	row, snapshot, err := prepareSample("test", 1, Metric{Details: d}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	d.Networks[0].Addresses[0] = "changed"
	*d.TcpConnectionCount = 5
	details := &snapshot.details
	checkPublic := func() {
		projected, err := details.decode()
		if err != nil || len(projected.GetNetworks()) != 1 || len(projected.Networks[0].Addresses) != 1 ||
			projected.Networks[0].Addresses[0] != "192.0.2.1" {
			t.Errorf("decoding snapshot: %v", err)
		}
	}
	checkPublic()
	if details.rendered != nil || details.wire == nil || *row.TCP != 0 || row.UDP != nil {
		t.Fatal("eager JSON or mutated sample")
	}
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(checkPublic)
		wg.Go(func() {
			data, err := details.json()
			if err != nil || !bytes.Equal(data, want) || len(details.rendered) == 0 || &data[0] != &details.rendered[0] {
				t.Errorf("private readers did not share the original snapshot: %v", err)
			}
		})
	}
	wg.Wait()
	checkPublic()
	if details.wire != nil {
		t.Fatal("retained more than one representation")
	}
}

// Make extensions to HostDetails exercise the same pre-ACK text checks.
func TestMetricDetailTextFields(t *testing.T) {
	d := new(agentv1.HostDetails)
	var visit func(protoreflect.Message)
	visit = func(m protoreflect.Message) {
		fields := m.Descriptor().Fields()
		for i := range fields.Len() {
			f := fields.Get(i)
			switch f.Kind() {
			case protoreflect.MessageKind:
				if f.IsList() {
					visit(m.Mutable(f).List().AppendMutable().Message())
				} else {
					visit(m.Mutable(f).Message())
				}
			case protoreflect.StringKind:
				for _, value := range []string{"a\x00b", "x\xff"} {
					if f.IsList() {
						m.Mutable(f).List().Append(protoreflect.ValueOfString(value))
					} else {
						m.Set(f, protoreflect.ValueOfString(value))
					}
					if _, _, err := prepareSample("test", 1, Metric{Details: d}, time.Now()); err == nil {
						t.Errorf("accepted %q in %s", value, f.FullName())
					}
					m.Clear(f)
				}
			}
		}
	}
	visit(d.ProtoReflect())
}

func TestMetricDetailCapacity(t *testing.T) {
	for _, input := range []*agentv1.HostDetails{
		nil, {},
		{Unavailable: []string{strings.Repeat("\x01", 512)}},
		{Unavailable: []string{strings.Repeat("a", maxAgentBytes/16)}},
	} {
		_, snapshot, err := prepareSample("test", 1, Metric{Details: input}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		var want []byte
		if input != nil {
			want, err = (protojson.MarshalOptions{UseProtoNames: true}).Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
		}
		d := &snapshot.details
		for range 2 {
			got, err := d.json()
			if err != nil || !bytes.Equal(got, want) || d.wire != nil {
				t.Fatalf("details length %d, expected %d: %v", len(got), len(want), err)
			}
		}
	}
}

func TestMetricDetailQueueAccounting(t *testing.T) {
	ids, err := idgen.New(1)
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(nil, ids)
	st := &metricStream{host: 1, refs: 1}
	st.bytes = st.baseline.size()
	buf := &s.metrics
	buf.agents = map[string]*metricStream{"a": st}
	buf.bytes = st.bytes
	at := time.Now().UTC().Truncate(time.Minute)
	accept := func() *metricDetails {
		t.Helper()
		m := Metric{Details: &agentv1.HostDetails{Unavailable: []string{strings.Repeat("\x01", 512)}}}
		if err := s.AcceptMetric("a", 1, m, at); err != nil {
			t.Fatal(err)
		}
		return &st.queue[0].latest.details
	}
	old, current := accept(), accept()
	before := buf.bytes
	if _, err := old.json(); err != nil || buf.bytes != before || st.bytes != before {
		t.Fatal("charged a replaced snapshot", err)
	}
	// The result must still be readable when the queue cannot grow.
	buf.bytes = maxPendingBytes
	got, err := current.json()
	if err != nil || len(got) <= current.size() || current.wire == nil || st.bytes != before || buf.bytes != maxPendingBytes {
		t.Fatal("a read displaced queued data", err)
	}
	buf.bytes = before
	got, err = current.json()
	if err != nil || current.wire != nil || st.bytes != buf.bytes || buf.bytes != st.baseline.size()+st.queue[0].size() {
		t.Fatal("failed to charge the retained JSON", err)
	}
	again, err := current.json()
	if err != nil || len(again) == 0 || &again[0] != &got[0] {
		t.Fatal("regenerated an expanded result", err)
	}
	s.dropMinute("a", st, "")
	if st.bytes != st.baseline.size() || buf.bytes != st.bytes {
		t.Fatal("stale queue charge after drop")
	}
}

// Each iteration represents a minute, including the one latest-row write.
func BenchmarkMetricDetails(b *testing.B) {
	d := &agentv1.HostDetails{System: &agentv1.SystemInfo{Os: "linux", Architecture: "amd64"}}
	for i := range 20 {
		d.Networks = append(d.Networks, &agentv1.NetworkStats{
			Name: fmt.Sprintf("net%d", i), Addresses: []string{fmt.Sprintf("192.0.2.%d", i+1)},
			BytesRecv: 1234567890, BytesSent: 2345678901, Role: agentv1.NetworkRole_NETWORK_ROLE_LOGICAL,
			RecvRate: new(1234.5), SendRate: new(876.5),
		})
	}
	at := time.Now()
	for _, readers := range []int{0, 1, 8} {
		b.Run(fmt.Sprintf("readers=%d", readers), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				for i := range 20 {
					_, s, err := prepareSample("test", 1, Metric{Details: d}, at)
					if err != nil {
						b.Fatal(err)
					}
					for range readers {
						data, err := s.details.json()
						if err != nil {
							b.Fatal(err)
						}
						_ = bytes.Clone(data)
					}
					if i == 19 {
						if _, err := s.details.json(); err != nil {
							b.Fatal(err)
						}
					}
				}
			}
		})
	}
}
