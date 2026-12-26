package counter

import (
	"sync/atomic"

	"github.com/wyx2685/v2node/limiter"

	fstats "github.com/xtls/xray-core/features/stats"
)

var _ fstats.Counter = (*XrayTrafficCounter)(nil)

type XrayTrafficCounter struct {
	V      *atomic.Int64
	Device *limiter.DeviceTraffic
}

func (c *XrayTrafficCounter) Value() int64 {
	return c.V.Load()
}

func (c *XrayTrafficCounter) Set(newValue int64) int64 {
	return c.V.Swap(newValue)
}

func (c *XrayTrafficCounter) Add(delta int64) int64 {
	if c.Device != nil {
		c.Device.Add(delta)
	}
	return c.V.Add(delta)
}
