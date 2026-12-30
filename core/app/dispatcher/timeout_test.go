package dispatcher

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/xtls/xray-core/common/buf"
	"github.com/xtls/xray-core/transport/pipe"
)

type deadlineReader struct {
	buf.Reader
	got time.Duration
}

func (r *deadlineReader) ReadMultiBufferTimeout(d time.Duration) (buf.MultiBuffer, error) {
	r.got = d
	return nil, buf.ErrReadTimeout
}

func TestTimedReaderDeadline(t *testing.T) {
	r := new(deadlineReader)
	c := CounterReader{Reader: timedReader(r), Counter: new(atomic.Int64)}
	_, err := c.ReadMultiBufferTimeout(17 * time.Millisecond)
	if err != buf.ErrReadTimeout || r.got != 17*time.Millisecond {
		t.Fatal(err, r.got)
	}
}

func TestTimedReaderFallback(t *testing.T) {
	r, w := pipe.New()
	defer r.Interrupt()
	c := CounterReader{Reader: timedReader(struct{ buf.Reader }{r}), Counter: new(atomic.Int64)}
	for i := 0; i < 3; i++ {
		if _, err := c.ReadMultiBufferTimeout(time.Millisecond); err != buf.ErrReadTimeout {
			t.Fatal(err)
		}
	}
	p := buf.New()
	p.WriteString("abc")
	if err := w.WriteMultiBuffer(buf.MultiBuffer{p}); err != nil {
		t.Fatal(err)
	}
	mb, err := c.ReadMultiBuffer()
	defer buf.ReleaseMulti(mb)
	if err != nil || mb.String() != "abc" || c.Counter.Load() != 3 {
		t.Fatal(err, c.Counter.Load())
	}
}
