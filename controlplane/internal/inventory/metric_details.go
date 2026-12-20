package inventory

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// Only the last point per minute needs JSON for storage. Earlier points
// need it only if a private reader requests the current host list.
type metricDetails struct {
	buffer   *metricBuffer
	agent    string
	mu       sync.Mutex
	wire     []byte
	rendered json.RawMessage
}

// Queue accounting reads the capacities under buffer.mu. Changing the
// representation of a queued snapshot requires both locks, details first.
func (d *metricDetails) size() int {
	return cap(d.wire) + cap(d.rendered)
}

func (d *metricDetails) freeze(v *agentv1.HostDetails) error {
	// PostgreSQL jsonb rejects U+0000. Check strings before acknowledging,
	// without confusing literal backslash escapes or binary zeros with NUL.
	if containsMetricNUL(v) {
		return errors.New("metric details contain NUL")
	}
	wire, err := proto.Marshal(v) // owns the bytes and validates UTF-8
	if err != nil {
		return err
	}
	// Check large outliers against the existing JSON admission limit before
	// ACK, even when their binary representation is much smaller.
	if len(wire) > maxAgentBytes/16 {
		d.rendered, err = (protojson.MarshalOptions{UseProtoNames: true}).Marshal(v)
		return err
	}
	d.wire = wire
	return nil
}

// json returns immutable bytes. The per-snapshot lock is never held by
// ingestion, and encoding never takes the shared metric buffer lock.
func (d *metricDetails) json() (json.RawMessage, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.wire == nil {
		return d.rendered, nil
	}
	v := new(agentv1.HostDetails)
	if err := proto.Unmarshal(d.wire, v); err != nil {
		return nil, err
	}
	// Typical reports expand about 3–4x. Cap the initial allocation for
	// outliers and charge only the capacity we actually retain.
	dst := make([]byte, 0, min(4*len(d.wire), 16<<10))
	out, err := (protojson.MarshalOptions{UseProtoNames: true}).MarshalAppend(dst, v)
	if err != nil {
		return nil, err
	}
	d.cache(out)
	return out, nil
}

// A reader may hold a snapshot that has since been replaced or flushed.
// Only charge it while the exact snapshot is still in this Agent's queue.
func (d *metricDetails) cache(out []byte) {
	if buf := d.buffer; buf != nil {
		buf.mu.Lock()
		defer buf.mu.Unlock()
		if st := buf.agents[d.agent]; st != nil {
			for _, batch := range st.queue {
				if batch.latest == nil || &batch.latest.details != d {
					continue
				}
				delta := cap(out) - d.size()
				if st.bytes+delta > maxAgentBytes || buf.bytes+delta > maxPendingBytes {
					// A read must never evict accepted samples.
					return
				}
				st.bytes += delta
				buf.bytes += delta
				break
			}
		}
	}
	d.wire, d.rendered = nil, out
}

// A public monitor reload can read either representation without
// materializing private JSON on a cache miss.
func (d *metricDetails) decode() (*agentv1.HostDetails, error) {
	d.mu.Lock()
	wire, rendered := d.wire, d.rendered
	d.mu.Unlock()
	if wire == nil && rendered == nil {
		return nil, nil
	}
	v := new(agentv1.HostDetails)
	if wire != nil {
		return v, proto.Unmarshal(wire, v)
	}
	return v, protojson.Unmarshal(rendered, v)
}

func containsMetricNUL(d *agentv1.HostDetails) bool {
	hasNUL := func(s string) bool { return strings.IndexByte(s, 0) >= 0 }
	if s := d.System; s != nil {
		if hasNUL(s.Hostname) || hasNUL(s.Os) || hasNUL(s.Platform) || hasNUL(s.PlatformVersion) ||
			hasNUL(s.KernelVersion) || hasNUL(s.Architecture) || hasNUL(s.VirtualizationSystem) ||
			hasNUL(s.VirtualizationRole) || hasNUL(s.CpuModel) {
			return true
		}
	}
	for _, disk := range d.Disks {
		if hasNUL(disk.GetMountpoint()) || hasNUL(disk.GetFilesystem()) {
			return true
		}
	}
	for _, network := range d.Networks {
		if hasNUL(network.GetName()) || hasNUL(network.GetMaster()) {
			return true
		}
		for _, address := range network.GetAddresses() {
			if hasNUL(address) {
				return true
			}
		}
	}
	for _, name := range d.Unavailable {
		if hasNUL(name) {
			return true
		}
	}
	return false
}
