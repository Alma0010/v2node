// Package evidencelog collects bounded, metadata-only connection observations.
// It never stores records on disk and does not block the forwarding path.
package evidencelog

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/netip"
	"strings"
	"sync/atomic"
	"time"
)

type Record struct {
	Sequence     uint64 `json:"seq"`
	UID          int    `json:"uid"`
	SourceIP     string `json:"source_ip"`
	SourcePort   uint16 `json:"source_port"`
	Target       string `json:"target"`
	SniffedHost  string `json:"sniffed_host,omitempty"`
	TargetPort   uint16 `json:"target_port"`
	Network      string `json:"network"`
	ObservedAtMS int64  `json:"observed_at_ms"`
}

type Stats struct {
	Full         uint64 `json:"queue_full"`
	Invalid      uint64 `json:"invalid_metadata"`
	Unresolved   uint64 `json:"unresolved_user"`
	PolicyPaused bool   `json:"policy_paused"`
	PausedAtMS   int64  `json:"paused_at_ms"`
	ResumedAtMS  int64  `json:"resumed_at_ms"`
}

type Collector struct {
	instance     string
	limit        int64
	queue        chan Record
	inflight     atomic.Int64
	sequence     atomic.Uint64
	full         atomic.Uint64
	invalid      atomic.Uint64
	unresolved   atomic.Uint64
	policyPaused atomic.Bool
	pausedAtMS   atomic.Int64
	resumedAtMS  atomic.Int64
	pending      []Record // only the single reporting worker accesses pending
}

func New(limit int) (*Collector, error) {
	if limit <= 0 || limit > 8192 {
		return nil, errors.New("invalid connection observation capacity")
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, err
	}
	return &Collector{instance: hex.EncodeToString(id[:]), limit: int64(limit), queue: make(chan Record, limit)}, nil
}

func (c *Collector) Instance() string { return c.instance }

func (c *Collector) Unresolved() { c.unresolved.Add(1) }

func (c *Collector) Stats() Stats {
	return Stats{Full: c.full.Load(), Invalid: c.invalid.Load(), Unresolved: c.unresolved.Load(),
		PolicyPaused: c.policyPaused.Load(), PausedAtMS: c.pausedAtMS.Load(), ResumedAtMS: c.resumedAtMS.Load()}
}

// The policy worker records periods where collection was paused after losing
// contact with the panel; the number of unobserved connections is unknowable.
func (c *Collector) Pause(at time.Time) {
	if c.policyPaused.CompareAndSwap(false, true) {
		c.pausedAtMS.Store(at.UnixMilli())
	}
}
func (c *Collector) Resume(at time.Time) {
	if c.policyPaused.CompareAndSwap(true, false) {
		c.resumedAtMS.Store(at.UnixMilli())
	}
}

// validHost accepts an IP literal or a DNS name, never a URL, path or payload.
func validHost(value string) (string, bool) {
	if len(value) > 0 && ((value[0] >= '0' && value[0] <= '9') || strings.IndexByte(value, ':') >= 0) {
		if addr, err := netip.ParseAddr(value); err == nil {
			if addr.Zone() != "" {
				return "", false
			}
			return addr.Unmap().String(), true
		}
	}
	value = strings.TrimSuffix(value, ".")
	if len(value) == 0 || len(value) > 253 {
		return "", false
	}
	label := 0
	for i := 0; i < len(value); i++ {
		ch := value[i]
		if ch == '.' {
			if label == 0 || label > 63 {
				return "", false
			}
			label = 0
			continue
		}
		if !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') ||
			(ch >= '0' && ch <= '9') || ch == '-' || ch == '_') {
			return "", false
		}
		label++
	}
	if label == 0 || label > 63 {
		return "", false
	}
	return strings.ToLower(value), true
}

// Observe returns immediately when the bounded in-memory queue is full.
func (c *Collector) Observe(uid int, source string, sourcePort uint16, target, sniffed, network string, targetPort uint16, at time.Time) {
	ip, err := netip.ParseAddr(source)
	host, ok := validHost(target)
	if uid <= 0 || err != nil || ip.Zone() != "" || ip.IsUnspecified() || !ok ||
		targetPort == 0 || (network != "tcp" && network != "udp") || at.IsZero() {
		c.invalid.Add(1)
		return
	}
	name := ""
	if sniffed != "" {
		var valid bool
		name, valid = validHost(sniffed)
		if !valid {
			name = ""
		}
	}
	if c.inflight.Add(1) > c.limit {
		c.inflight.Add(-1)
		c.full.Add(1)
		return
	}
	record := Record{Sequence: c.sequence.Add(1), UID: uid, SourceIP: ip.Unmap().String(), SourcePort: sourcePort,
		Target: host, SniffedHost: name, TargetPort: targetPort, Network: network, ObservedAtMS: at.UnixMilli()}
	select {
	case c.queue <- record:
	default:
		c.inflight.Add(-1)
		c.full.Add(1)
	}
}

// Take and Acknowledge are called by one reporting worker. A taken batch
// remains counted until acknowledged, including while it is being retried.
func (c *Collector) Take(limit int) []Record {
	if limit <= 0 {
		return nil
	}
	if len(c.pending) > 0 {
		return append([]Record(nil), c.pending...)
	}
	// Only the reporting worker drains the queue. New arrivals can wait
	// for the next batch, while retries above keep their original size.
	limit = min(limit, len(c.queue))
	if limit == 0 {
		return nil
	}
	if cap(c.pending) < limit {
		c.pending = make([]Record, limit)
	} else {
		c.pending = c.pending[:limit]
	}
	for i := range c.pending {
		c.pending[i] = <-c.queue
	}
	return append([]Record(nil), c.pending...)
}

func (c *Collector) Acknowledge(records []Record) error {
	if len(records) != len(c.pending) {
		return errors.New("connection observation acknowledgement mismatch")
	}
	for i := range records {
		if records[i].Sequence != c.pending[i].Sequence {
			return errors.New("connection observation acknowledgement mismatch")
		}
	}
	clear(c.pending)
	c.pending = c.pending[:0]
	c.inflight.Add(-int64(len(records)))
	return nil
}
