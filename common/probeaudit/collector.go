// Package probeaudit collects a bounded set of explicitly selected destination
// observations. A selected destination is a clue, not proof of abuse.
package probeaudit

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/netip"
	"strings"
	"sync"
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
}

type Collector struct {
	mu       sync.Mutex
	instance string
	sequence uint64
	max      int
	dropped  uint64
	queue    []Sample
}

func New(max int) (*Collector, error) {
	if max <= 0 {
		return nil, fmt.Errorf("probe observation capacity must be positive")
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return nil, fmt.Errorf("probe observation identity: %w", err)
	}
	return &Collector{instance: hex.EncodeToString(random[:]), max: max}, nil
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
func Selected(requestedHost, sniffedHost string) bool {
	if _, err := netip.ParseAddr(strings.TrimSpace(requestedHost)); err == nil {
		return target(sniffedHost) != ""
	}
	return target(requestedHost) != ""
}

func (c *Collector) Observe(uid int, sourceIP, requestedHost, sniffedHost, network string, port uint16, at time.Time) {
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
	host, source := target(requestedHost), "requested"
	if requestedByIP {
		host, source = target(sniffedHost), "sniffed"
	}
	if host == "" {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.queue) >= c.max {
		c.dropped++
		return
	}
	c.sequence++
	sample := Sample{ID: fmt.Sprintf("%s-%x", c.instance, c.sequence), UID: uid,
		SourceIP: ip.Unmap().String(), Target: host, TargetSource: source,
		Network: network, Port: port, RequestedByIP: requestedByIP, ObservedAtMS: at.UnixMilli()}
	if requestedByIP {
		sample.DestinationIP = destinationIP.Unmap().String()
	}
	c.queue = append(c.queue, sample)
}

// Snapshot and Acknowledge must be called by one sender at a time. Samples
// remain queued after an uncertain response, retaining the same IDs on retry.
func (c *Collector) Snapshot(limit int) []Sample {
	c.mu.Lock()
	defer c.mu.Unlock()
	if limit <= 0 || limit > len(c.queue) {
		limit = len(c.queue)
	}
	return append([]Sample(nil), c.queue[:limit]...)
}

func (c *Collector) Acknowledge(samples []Sample) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(samples) > len(c.queue) {
		return fmt.Errorf("probe observation acknowledgement exceeds queue")
	}
	for i := range samples {
		if samples[i].ID != c.queue[i].ID {
			return fmt.Errorf("probe observation acknowledgement does not match queue")
		}
	}
	remaining := copy(c.queue, c.queue[len(samples):])
	clear(c.queue[remaining:])
	c.queue = c.queue[:remaining]
	return nil
}

func (c *Collector) Dropped() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.dropped
}
