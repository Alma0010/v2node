package evidencelog

import (
	"testing"
	"time"
)

func TestPartialBatchAndRetryIsolation(t *testing.T) {
	c, _ := New(8192)
	if got := c.Take(512); len(got) != 0 {
		t.Fatal("non-empty initial batch")
	}
	for i := 0; i < 3; i++ {
		c.Observe(1, "192.0.2.1", 1, "example.org", "", "tcp", 443, time.Now())
	}
	first := c.Take(2)
	first[0].Sequence = 0
	if c.Acknowledge(first) == nil {
		t.Fatal("accepted modified acknowledgement")
	}
	retry := c.Take(2)
	if len(retry) != 2 || retry[0].Sequence != 1 || c.Acknowledge(retry) != nil {
		t.Fatal("retry corrupted")
	}
	tail := c.Take(512)
	if len(tail) != 1 || tail[0].Sequence != 3 || c.Acknowledge(tail) != nil || c.inflight.Load() != 0 {
		t.Fatal("incorrect remainder")
	}
}

func BenchmarkEvidenceIdle(b *testing.B) {
	c, _ := New(8192)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		c.Take(512)
	}
}

func BenchmarkEvidenceSmallBatch(b *testing.B) {
	c, _ := New(8192)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		c.inflight.Add(1)
		c.queue <- Record{Sequence: uint64(i + 1)}
		if err := c.Acknowledge(c.Take(512)); err != nil {
			b.Fatal(err)
		}
	}
}
