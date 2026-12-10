// Package probeaudit collects a bounded set of explicitly selected destination
// observations. A selected destination is a clue, not proof of abuse.
package probeaudit

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// These public services are often used by node checks, but can also be used by
// ordinary customers. Exact matching avoids collecting unrelated destinations.
var targets = map[string]struct{}{
	"api.ip.sb": {}, "api.ipify.org": {}, "api.nn.ci": {},
	"ifconfig.co": {}, "ip.gs": {}, "ip.zxinc.org": {}, "ipinfo.io": {},
	"ipwho.is": {}, "jsonip.com": {}, "telegram.org": {},
	"twitter.com": {}, "www.facebook.com": {},
}

// Literal IP/port pairs visible in the supplied example. They are observed
// destinations, not a verified list of dedicated echo servers.
var exampleIPs = map[string]uint16{
	"103.41.2.6": 80, "104.244.42.197": 443, "117.149.203.79": 80,
	"220.185.184.53": 80, "220.185.184.84": 80, "8.138.80.41": 8899,
}

type Metadata struct {
	TLSConnectionID string
	TLSHelloHash    string
	TLSHelloLimited bool
	ClientName      string // present, absent, or unknown; never the raw name
	AnyTLS0011      bool
	OuterJA4Match   bool
	InnerJA4Match   bool
	Policy          *Policy // immutable snapshot; never serialized
	ClientDigest    string
	OuterJA4        string
	InnerJA4        string
	MatchedRules    []string
}

func (m Metadata) TripleMatch() bool {
	return m.AnyTLS0011 && m.OuterJA4Match && m.InnerJA4Match
}

type Sample struct {
	ID            string
	UID           int
	SourceIP      string
	Target        string
	TargetSource  string
	Network       string
	Port          uint16
	RequestedByIP bool
	DestinationIP string
	ObservedAtMS  int64
	Metadata      Metadata
}

// Sample delivery is bounded across both the incoming queue and the pending
// report. A slow reporter cannot make an authenticated proxy connection wait.
type Collector struct {
	instance         string
	sequence         atomic.Uint64
	max              int64
	dropped          atomic.Uint64
	queued           atomic.Int64
	incoming         chan Sample
	senderMu         sync.Mutex
	pending          []Sample
	fingerprints     [64]fingerprintShard
	fingerprintCount atomic.Int64
}

type fingerprintShard struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

func New(max int) (*Collector, error) {
	if max <= 0 {
		return nil, fmt.Errorf("probe observation capacity must be positive")
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return nil, fmt.Errorf("probe observation identity: %w", err)
	}
	return &Collector{instance: hex.EncodeToString(random[:]), max: int64(max), incoming: make(chan Sample, max)}, nil
}

func (c *Collector) nextID() string {
	return c.instance + "-" + strconv.FormatUint(c.sequence.Add(1), 16)
}

// enqueue never waits for the reporting worker. queued includes records that
// are being retried, so the complete in-memory buffer respects the same limit.
func (c *Collector) enqueue(sample Sample) bool {
	if c.queued.Add(1) > c.max {
		c.queued.Add(-1)
		c.dropped.Add(1)
		return false
	}
	select {
	case c.incoming <- sample:
		return true
	default:
		c.queued.Add(-1)
		c.dropped.Add(1)
		return false
	}
}

func target(value string) string {
	value = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(value)), ".")
	if _, ok := targets[value]; ok {
		return value
	}
	return ""
}

// Observe does not read traffic payloads. sniffedHost is a domain already
// obtained by the dispatcher's existing HTTP/TLS/QUIC sniffer, when available.
// A sniffed name is client-supplied and is not proof of the server's identity.
func Selected(requestedHost, sniffedHost string, port uint16) bool {
	if port == 0 {
		return false
	}
	if ip, err := netip.ParseAddr(strings.TrimSpace(requestedHost)); err == nil {
		return target(sniffedHost) != "" || exampleIPs[ip.Unmap().String()] == port
	}
	return target(requestedHost) != ""
}

func (c *Collector) Observe(uid int, sourceIP, requestedHost, sniffedHost, network string, port uint16, at time.Time) {
	c.ObserveWithMetadata(uid, sourceIP, requestedHost, sniffedHost, network, port, at, Metadata{})
}

func (c *Collector) ObserveWithMetadata(uid int, sourceIP, requestedHost, sniffedHost, network string, port uint16, at time.Time, meta Metadata) {
	if uid <= 0 || port == 0 || (network != "tcp" && network != "udp") {
		return
	}
	ip, err := netip.ParseAddr(strings.TrimSpace(sourceIP))
	if err != nil || ip.IsUnspecified() {
		return
	}
	requestedHost = strings.TrimSpace(requestedHost)
	destinationIP, ipErr := netip.ParseAddr(requestedHost)
	requestedByIP := ipErr == nil
	host, source := "", ""
	if meta.Policy != nil {
		host, source = meta.Policy.Target(requestedHost, sniffedHost, port)
	} else {
		host, source = target(requestedHost), "requested"
		if requestedByIP {
			host, source = target(sniffedHost), "sniffed"
			if host == "" && exampleIPs[destinationIP.Unmap().String()] == port {
				host, source = destinationIP.Unmap().String(), "requested_ip"
			}
		}
	}
	if host == "" {
		return
	}

	sample := Sample{ID: c.nextID(), UID: uid,
		SourceIP: ip.Unmap().String(), Target: host, TargetSource: source,
		Network: network, Port: port, RequestedByIP: requestedByIP, ObservedAtMS: at.UnixMilli(), Metadata: meta}
	if requestedByIP {
		sample.DestinationIP = destinationIP.Unmap().String()
	}
	c.enqueue(sample)
}

// ObserveFingerprint records one metadata-only sample per outer TLS connection
// when the AnyTLS client omitted its name or the example's three signals match.
// It never retains an unrelated target.
func (c *Collector) ObserveFingerprint(uid int, sourceIP string, at time.Time, meta Metadata) {
	if uid <= 0 || (meta.ClientName != "absent" && !meta.TripleMatch() && len(meta.MatchedRules) == 0) || len(meta.TLSConnectionID) != 32 || len(meta.TLSHelloHash) != 64 {
		return
	}
	if _, err := hex.DecodeString(meta.TLSConnectionID); err != nil {
		return
	}
	if _, err := hex.DecodeString(meta.TLSHelloHash); err != nil {
		return
	}
	ip, err := netip.ParseAddr(strings.TrimSpace(sourceIP))
	if err != nil || ip.IsUnspecified() {
		return
	}
	// Connection IDs are random hex, so their first byte distributes locks.
	// Contention can only affect this one fingerprint, never proxy forwarding.
	prefix, _ := hex.DecodeString(meta.TLSConnectionID[:2])
	shard := &c.fingerprints[int(prefix[0])%len(c.fingerprints)]
	if !shard.mu.TryLock() {
		c.dropped.Add(1)
		return
	}
	defer shard.mu.Unlock()
	previous, exists := shard.seen[meta.TLSConnectionID]
	if exists && at.Sub(previous) < 10*time.Minute {
		return
	}
	if !exists && c.fingerprintCount.Add(1) > c.max {
		c.fingerprintCount.Add(-1)
		c.dropped.Add(1)
		return
	}
	sample := Sample{ID: c.nextID(), UID: uid,
		SourceIP: ip.Unmap().String(), TargetSource: "fingerprint_only", Network: "tcp", ObservedAtMS: at.UnixMilli(), Metadata: meta}
	if !c.enqueue(sample) {
		if !exists {
			c.fingerprintCount.Add(-1)
		}
		return
	}
	if shard.seen == nil {
		shard.seen = make(map[string]time.Time)
	}
	shard.seen[meta.TLSConnectionID] = at
}

// Snapshot and Acknowledge are called by one reporter. Samples stay in the
// pending buffer after an uncertain acknowledgement, with stable identities.
func (c *Collector) Snapshot(limit int) []Sample {
	c.senderMu.Lock()
	defer c.senderMu.Unlock()
	if limit <= 0 || int64(limit) > c.max {
		limit = int(c.max)
	}
	for len(c.pending) < limit {
		select {
		case sample := <-c.incoming:
			c.pending = append(c.pending, sample)
		default:
			return append([]Sample(nil), c.pending...)
		}
	}
	return append([]Sample(nil), c.pending[:limit]...)
}

func (c *Collector) Acknowledge(samples []Sample) error {
	c.senderMu.Lock()
	defer c.senderMu.Unlock()
	if len(samples) > len(c.pending) {
		return fmt.Errorf("probe observation acknowledgement exceeds queue")
	}
	for i := range samples {
		if samples[i].ID != c.pending[i].ID {
			return fmt.Errorf("probe observation acknowledgement does not match queue")
		}
	}
	remaining := copy(c.pending, c.pending[len(samples):])
	clear(c.pending[remaining:])
	c.pending = c.pending[:remaining]
	c.queued.Add(-int64(len(samples)))
	return nil
}

// PruneFingerprints runs on the reporting worker, never on a proxy connection.
func (c *Collector) PruneFingerprints(before time.Time) {
	for i := range c.fingerprints {
		shard := &c.fingerprints[i]
		shard.mu.Lock()
		for id, seen := range shard.seen {
			if !seen.After(before) {
				delete(shard.seen, id)
				c.fingerprintCount.Add(-1)
			}
		}
		shard.mu.Unlock()
	}
}

func (c *Collector) Dropped() uint64 { return c.dropped.Load() }
