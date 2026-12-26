package counter

import (
	"sync/atomic"
	"testing"

	panel "github.com/wyx2685/v2node/api/v2board"
	"github.com/wyx2685/v2node/common/format"
	"github.com/wyx2685/v2node/limiter"
)

func TestBillingIndependentOfOnlineThreshold(t *testing.T) {
	limiter.Init()
	l := limiter.AddLimiter("vless", "case", []panel.UserInfo{{Id: 1, Uuid: "a"}}, nil, 1)
	_, _, m := l.CheckDevice(format.UserTag("case", "a"), "192.0.2.1", true)
	up := XrayTrafficCounter{V: new(atomic.Int64), Device: m}
	down := XrayTrafficCounter{V: new(atomic.Int64), Device: m}
	up.Add(500)
	if up.Set(0) != 500 {
		t.Fatal("upload missing")
	}
	down.Add(500)
	if got, _ := l.GetOnlineDevice(); len(*got) != 1 {
		t.Fatal(got)
	}
	down.Add(999)
	if got, _ := l.GetOnlineDevice(); len(*got) != 0 || down.Value() != 1499 {
		t.Fatal(got, down.Value())
	}
}
