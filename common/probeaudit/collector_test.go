package probeaudit

import (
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
		t.Fatalf("lost or duplicate samples: %d %d", len(samples), len(ids))
	}
}
