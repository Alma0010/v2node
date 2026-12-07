package evidencelog

import (
	"sync"
	"testing"
	"time"
)

func TestMetadataOnlyAndBoundedRetry(t *testing.T) {
	c, err := New(2)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1700000000, 0)
	c.Observe(7, "192.0.2.1", 50000, "2001:db8::1", "API.EXAMPLE.", "tcp", 443, at)
	c.Observe(8, "2001:db8::2", 0, "example.org", "", "udp", 53, at)
	first := c.Take(1)
	if len(first) != 1 || first[0].Target != "2001:db8::1" || first[0].SniffedHost != "api.example" || first[0].SourcePort != 50000 {
		t.Fatalf("unexpected record: %+v", first)
	}
	c.Observe(9, "192.0.2.3", 3, "new.example", "", "tcp", 443, at)
	if c.Stats().Full != 1 {
		t.Fatal("in-flight retry did not count against capacity")
	}
	if retry := c.Take(2); len(retry) != 1 || retry[0].Sequence != first[0].Sequence {
		t.Fatal("retry batch changed")
	}
	if err := c.Acknowledge(first); err != nil {
		t.Fatal(err)
	}
	c.Observe(9, "192.0.2.3", 3, "new.example", "", "tcp", 443, at)
	rest := c.Take(2)
	if len(rest) != 2 || rest[0].UID != 8 || rest[1].UID != 9 {
		t.Fatalf("unexpected queued records: %+v", rest)
	}
}

func TestRejectsPathsAndMalformedTargets(t *testing.T) {
	c, _ := New(16)
	at := time.Now()
	for _, target := range []string{"https://example.org/secret", "example.org/path", "example.org?token=x", "foo\nbar", "a..b", ""} {
		c.Observe(1, "192.0.2.1", 1, target, "", "tcp", 443, at)
	}
	if len(c.Take(16)) != 0 || c.Stats().Invalid != 6 {
		t.Fatalf("malformed target accepted: %+v", c.Stats())
	}
	c.Observe(1, "192.0.2.1", 1, "example.org", "api.example/path", "tcp", 443, at)
	got := c.Take(1)
	if len(got) != 1 || got[0].SniffedHost != "" {
		t.Fatal("invalid sniffed host leaked")
	}
}

func TestConcurrentObservationDoesNotLoseRecordsBelowCapacity(t *testing.T) {
	c, _ := New(4096)
	var wg sync.WaitGroup
	for n := 0; n < 8; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				c.Observe(1, "192.0.2.1", 10, "example.org", "", "tcp", 443, time.Now())
			}
		}()
	}
	wg.Wait()
	all := c.Take(4096)
	seen := map[uint64]bool{}
	for _, r := range all {
		seen[r.Sequence] = true
	}
	if len(all) != 4000 || len(seen) != 4000 || c.Stats().Full != 0 {
		t.Fatalf("records=%d unique=%d stats=%+v", len(all), len(seen), c.Stats())
	}
}

func TestPolicyOutageIsReportedAsCoverageGap(t *testing.T) {
	c, _ := New(8)
	start := time.Unix(1700000000, 0)
	c.Pause(start)
	c.Pause(start.Add(time.Minute))
	if s := c.Stats(); !s.PolicyPaused || s.PausedAtMS != start.UnixMilli() {
		t.Fatalf("pause not tracked: %+v", s)
	}
	c.Resume(start.Add(2 * time.Minute))
	if s := c.Stats(); s.PolicyPaused || s.PausedAtMS != start.UnixMilli() || s.ResumedAtMS != start.Add(2*time.Minute).UnixMilli() {
		t.Fatalf("recovery not tracked: %+v", s)
	}
}

// Include bounded queue draining so this measures accepted observations,
// rather than the cheaper full-queue drop path.
func BenchmarkAcceptedObservations(b *testing.B) {
	c, err := New(8192)
	if err != nil {
		b.Fatal(err)
	}
	at := time.Unix(1700000000, 0)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		c.Observe(7, "2001:db8::1", 54321, "198.51.100.8", "www.example.org", "tcp", 443, at)
		if i%512 == 511 {
			if err := c.Acknowledge(c.Take(512)); err != nil {
				b.Fatal(err)
			}
		}
	}
	b.StopTimer()
	if c.Stats().Full != 0 || c.Stats().Invalid != 0 {
		b.Fatalf("benchmark did not record accepted observations: %+v", c.Stats())
	}
}
