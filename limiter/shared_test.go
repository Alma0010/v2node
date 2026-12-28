package limiter

import (
	"sync"
	"testing"

	panel "github.com/wyx2685/v2node/api/v2board"
	"github.com/wyx2685/v2node/common/format"
)

func TestSharedExitAccounting(t *testing.T) {
	Init()
	a, b := panel.UserInfo{Id: 1, Uuid: "a", DeviceLimit: 1}, panel.UserInfo{Id: 2, Uuid: "b", DeviceLimit: 1}
	l := AddLimiter("vless", "case", []panel.UserInfo{a, b}, map[int]int{})
	check := func(name string) bool {
		_, rejected := l.CheckLimit(format.UserTag("case", name), "192.0.2.1", true)
		return rejected
	}
	if check("a") {
		t.Fatal("first device rejected")
	}
	l.GetOnlineDevice()
	l.SetAliveList(map[int]int{1: 1, 2: 1})
	if !check("b") {
		t.Error("another account at device cap was admitted")
	}
	if check("a") {
		t.Error("returning device rejected")
	}
}

func TestBothReturning(t *testing.T) {
	Init()
	a, b := panel.UserInfo{Id: 1, Uuid: "a", DeviceLimit: 1}, panel.UserInfo{Id: 2, Uuid: "b", DeviceLimit: 1}
	l := AddLimiter("vless", "case", []panel.UserInfo{a, b}, map[int]int{})
	check := func(name string) bool {
		_, rejected := l.CheckLimit(format.UserTag("case", name), "192.0.2.1", true)
		return rejected
	}
	if check("a") || check("b") {
		t.Fatal("setup")
	}
	l.GetOnlineDevice()
	l.SetAliveList(map[int]int{1: 1, 2: 1})
	if check("a") || check("b") {
		t.Error("returning device rejected")
	}
}

func BenchmarkSameAddress(b *testing.B) {
	Init()
	u := panel.UserInfo{Id: 1, Uuid: "a", DeviceLimit: 1}
	l := AddLimiter("vless", "case", []panel.UserInfo{u}, map[int]int{})
	tag := format.UserTag("case", "a")
	l.CheckLimit(tag, "192.0.2.1", true)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		l.CheckLimit(tag, "192.0.2.1", true)
	}
}

func TestOnlineIntervals(t *testing.T) {
	Init()
	u := panel.UserInfo{Id: 1, Uuid: "a"}
	tag := format.UserTag("case", "a")
	for _, proto := range []string{"vless", "tuic", "hysteria2"} {
		t.Run(proto, func(t *testing.T) {
			l := AddLimiter(proto, "case", []panel.UserInfo{u}, nil, 1)
			meter := func(ip string) *DeviceTraffic {
				_, reject, m := l.CheckDevice(tag, ip, proto == "vless")
				if reject || m == nil {
					t.Fatal("missing meter")
				}
				return m
			}
			check := func(want int) {
				t.Helper()
				got, err := l.GetOnlineDevice()
				if err != nil || len(*got) != want || want == 1 && ((*got)[0].UID != 1 || (*got)[0].IP != "192.0.2.1") {
					t.Fatalf("want %d, got %v, %v", want, got, err)
				}
			}
			a, b := meter("192.0.2.1"), meter("::ffff:192.0.2.1")
			a.Add(600)
			b.Add(400)
			meter("192.0.2.2").Add(999)
			check(1)
			check(0)
			a.Add(999)
			check(0)
			a.Add(1)
			check(0)
			b.Add(1000)
			check(1)
			a.Add(1000)
			l.UpdateUser("case", []panel.UserInfo{u}, []panel.UserInfo{u}, nil)
			b.Add(1000)
			check(0)
			meter("192.0.2.1").Add(1000)
			check(1)
		})
	}
	l := AddLimiter("vless", "case", []panel.UserInfo{u}, nil)
	if _, reject, m := l.CheckDevice(tag, "192.0.2.1", true); reject || m != nil {
		t.Fatal("unexpected meter or rejection")
	}
}

func TestConcurrentOnlineRotation(t *testing.T) {
	Init()
	u := panel.UserInfo{Id: 1, Uuid: "a"}
	tag := format.UserTag("case", "a")
	l := AddLimiter("vless", "case", []panel.UserInfo{u}, nil, 1)
	_, _, m := l.CheckDevice(tag, "192.0.2.1", true)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 500; j++ {
				m.Add(1000)
				if _, reject := l.CheckLimit(tag, "192.0.2.1", true); reject {
					t.Error("rejected")
					return
				}
			}
		}()
	}
	for i := 0; i < 100; i++ {
		l.UpdateUser("case", nil, nil, []panel.UserInfo{u})
		l.GetOnlineDevice()
	}
	wg.Wait()
	m.Add(1000)
	if got, _ := l.GetOnlineDevice(); len(*got) != 1 {
		t.Fatal(got)
	}
}

func TestOpenDeviceLifetime(t *testing.T) {
	Init()
	users := []panel.UserInfo{{Id: 1, Uuid: "a", DeviceLimit: 1}}
	l := AddLimiter("vless", "case", users, nil)
	tag := format.UserTag("case", "a")
	open := func() *Lease {
		_, reject, m, s := l.OpenDevice(tag, "192.0.2.1", true)
		if reject || s == nil || m != nil {
			t.Fatal("open failed")
		}
		return s
	}
	check := func(n int) {
		t.Helper()
		got, _ := l.GetOnlineDevice()
		if len(*got) != n {
			t.Fatalf("got %v, want %d", *got, n)
		}
	}
	a, b := open(), open()
	check(1)
	l.SetAliveList(map[int]int{1: 1})
	a.Release()
	check(1)
	check(1)
	c := open()
	b.Release()
	check(1)
	c.Release()
	check(0)
	l.SetAliveList(nil)
	old := open()
	l.UpdateUser("case", nil, users, nil)
	l.UpdateUser("case", users, nil, nil)
	check(0)
	next := open()
	old.Release()
	check(1)
	check(1)
	next.Release()
	check(0)
}
