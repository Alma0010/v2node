package dispatcher

import (
	"sync/atomic"
	"time"

	"github.com/wyx2685/v2node/limiter"

	"github.com/xtls/xray-core/common/buf"
)

var _ buf.TimeoutReader = (*CounterReader)(nil)

type CounterReader struct {
	Reader  buf.TimeoutReader
	Counter *atomic.Int64
	Device  *limiter.DeviceTraffic
}

func (c *CounterReader) ReadMultiBufferTimeout(timeout time.Duration) (buf.MultiBuffer, error) {
	mb, err := c.Reader.ReadMultiBufferTimeout(timeout)
	if err != nil {
		return nil, err
	}
	c.record(mb)
	return mb, nil
}

func (c *CounterReader) ReadMultiBuffer() (buf.MultiBuffer, error) {
	mb, err := c.Reader.ReadMultiBuffer()
	if err != nil {
		return nil, err
	}
	c.record(mb)
	return mb, nil
}

func (c *CounterReader) record(mb buf.MultiBuffer) {
	if n := int64(mb.Len()); n > 0 {
		c.Counter.Add(n)
		if c.Device != nil {
			c.Device.Add(n)
		}
	}
}
