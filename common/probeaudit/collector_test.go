package probeaudit

import (
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCollectsOnlySelectedObservedTargets(t *testing.T) {
	c, err := New(8)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1700000000, 123000000)
	c.Observe(1, "192.0.2.10", "API.IP.SB.", "", "tcp", 443, at)
	c.Observe(1, "2001:db8::1", "198.51.100.5", "api.ipify.org", "tcp", 443, at)
	c.Observe(1, "192.0.2.10", "private.example", "api.ip.sb", "tcp", 443, at)
	c.Observe(1, "192.0.2.10", "not-api.ip.sb", "", "tcp", 443, at)
	c.Observe(1, "192.0.2.10", "198.51.100.5", "", "tcp", 443, at)
	c.Observe(1, "invalid", "api.ip.sb", "", "tcp", 443, at)
	c.Observe(0, "192.0.2.10", "api.ip.sb", "", "tcp", 443, at)
	got := c.Snapshot(0)
	if len(got) != 2 {
		t.Fatalf("expected two selected observations: %#v", got)
	}
	if got[0].Target != "api.ip.sb" || got[0].TargetSource != "requested" || got[0].RequestedByIP || got[0].ObservedAtMS != at.UnixMilli() {
		t.Fatalf("incorrect requested host: %#v", got[0])
	}
	if got[1].Target != "api.ipify.org" || got[1].TargetSource != "sniffed" || !got[1].RequestedByIP || got[1].DestinationIP != "198.51.100.5" {
		t.Fatalf("incorrect sniffed host: %#v", got[1])
	}
}

func TestQueueRetryOverflowAndAcknowledgement(t *testing.T) {
	c, err := New(2)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		c.Observe(1, "192.0.2.10", "api.ip.sb", "", "tcp", 443, time.Now())
	}
	first := c.Snapshot(1)
	if len(first) != 1 || c.Dropped() != 1 || c.Snapshot(1)[0].ID != first[0].ID {
		t.Fatal("bounded retry identity failed")
	}
	bad := append([]Sample(nil), first...)
	bad[0].ID = "wrong"
	if c.Acknowledge(bad) == nil || len(c.Snapshot(0)) != 2 {
		t.Fatal("mismatched acknowledgement removed data")
	}
	if err := c.Acknowledge(first); err != nil {
		t.Fatal(err)
	}
	if len(c.Snapshot(0)) != 1 || c.Snapshot(0)[0].ID == first[0].ID {
		t.Fatal("acknowledgement removed the wrong data")
	}
}

func TestConcurrentCollection(t *testing.T) {
	c, err := New(512)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := 0; n < 100; n++ {
				c.Observe(1, "192.0.2.1", "api.ip.sb", "", "tcp", 443, time.Now())
			}
		}()
	}
	wg.Wait()
	samples := c.Snapshot(0)
	ids := make(map[string]struct{}, len(samples))
	for _, sample := range samples {
		ids[sample.ID] = struct{}{}
	}
	if len(samples) != 400 || len(ids) != 400 || c.Dropped() != 0 {
		t.Fatalf("unexpected loss or duplicate samples: got=%d unique=%d dropped=%d", len(samples), len(ids), c.Dropped())
	}
}

func TestExampleIPRequiresExactPortAndIsOnlyAClue(t *testing.T) {
	c, err := New(16)
	if err != nil {
		t.Fatal(err)
	}
	for ip, port := range exampleIPs {
		if !Selected(ip, "", port) || Selected(ip, "", port+1) {
			t.Fatalf("incorrect IP and port matching for %s", ip)
		}
		c.Observe(7, "192.0.2.1", ip, "", "tcp", port, time.Now())
	}
	if Selected("192.0.2.5", "", 80) || Selected("192.0.2.5", "", 0) {
		t.Fatal("unexpected IP accepted")
	}
	for _, sample := range c.Snapshot(0) {
		if sample.TargetSource != "requested_ip" || !sample.RequestedByIP || sample.Target != sample.DestinationIP {
			t.Fatalf("incorrect requested IP evidence: %#v", sample)
		}
	}
}

func TestFingerprintOnlyIsBoundedAndDoesNotStoreDestination(t *testing.T) {
	c, err := New(2)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1700000000, 0)
	meta := Metadata{TLSConnectionID: strings.Repeat("a", 32), TLSHelloHash: strings.Repeat("b", 64), ClientName: "absent"}
	c.ObserveFingerprint(7, "192.0.2.1", at, meta)
	c.ObserveFingerprint(7, "192.0.2.1", at.Add(time.Minute), meta)
	other := meta
	other.TLSConnectionID = strings.Repeat("c", 32)
	other.ClientName = "present"
	c.ObserveFingerprint(7, "192.0.2.1", at, other)
	got := c.Snapshot(0)
	if len(got) != 1 || got[0].TargetSource != "fingerprint_only" || got[0].Target != "" ||
		got[0].DestinationIP != "" || got[0].Port != 0 || got[0].RequestedByIP {
		t.Fatalf("metadata-only sample leaked a destination or counted a duplicate: %#v", got)
	}
	other.ClientName = "absent"
	c.ObserveFingerprint(7, "192.0.2.1", at, other)
	third := other
	third.TLSConnectionID = strings.Repeat("d", 32)
	c.ObserveFingerprint(7, "192.0.2.1", at, third)
	if len(c.Snapshot(0)) != 2 || c.Dropped() != 1 {
		t.Fatal("metadata queue was not bounded")
	}
}

// A stalled reporter must not stall proxy connections, and the lost sample
// must be retained when the bounded queue still has space.
func TestObservationDoesNotWaitForReporter(t *testing.T) {
	c, err := New(8)
	if err != nil {
		t.Fatal(err)
	}
	c.senderMu.Lock()
	done := make(chan struct{})
	go func() {
		c.Observe(1, "192.0.2.1", "api.ip.sb", "", "tcp", 443, time.Now())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		c.senderMu.Unlock()
		t.Fatal("observation waited for reporter lock")
	}
	c.senderMu.Unlock()
	if c.Dropped() != 0 || len(c.Snapshot(0)) != 1 {
		t.Fatal("reporter contention lost a sample")
	}
}

func TestFingerprintPruningRunsIndependently(t *testing.T) {
	c, err := New(1)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1700000000, 0)
	m := Metadata{TLSConnectionID: strings.Repeat("a", 32), TLSHelloHash: strings.Repeat("b", 64), ClientName: "absent"}
	c.ObserveFingerprint(7, "192.0.2.1", at, m)
	if err := c.Acknowledge(c.Snapshot(0)); err != nil {
		t.Fatal(err)
	}
	m.TLSConnectionID = strings.Repeat("c", 32)
	c.ObserveFingerprint(7, "192.0.2.1", at.Add(11*time.Minute), m)
	if c.Dropped() != 1 || len(c.Snapshot(0)) != 0 {
		t.Fatal("fingerprint map capacity was not enforced")
	}
	c.PruneFingerprints(at.Add(time.Minute))
	c.ObserveFingerprint(7, "192.0.2.1", at.Add(11*time.Minute), m)
	if len(c.Snapshot(0)) != 1 || c.Dropped() != 1 {
		t.Fatal("background cleanup did not release expired fingerprint")
	}
}
