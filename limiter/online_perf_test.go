package limiter

import (
	"strconv"
	"testing"

	panel "github.com/wyx2685/v2node/api/v2board"
	"github.com/wyx2685/v2node/common/format"
)

func BenchmarkOnlineCycle(b *testing.B) {
	for _, kb := range []int{0, 1} {
		b.Run(strconv.Itoa(kb), func(b *testing.B) {
			Init()
			users := make([]panel.UserInfo, 1024)
			tags := make([]string, len(users))
			for i := range users {
				users[i] = panel.UserInfo{Id: i + 1, Uuid: strconv.Itoa(i)}
				tags[i] = format.UserTag("perf", users[i].Uuid)
			}
			l := AddLimiter("vless", "perf", users, nil, kb)
			for b.Loop() {
				for _, tag := range tags {
					_, bad, m := l.CheckDevice(tag, "192.0.2.1", true)
					if bad {
						b.Fatal("rejected")
					}
					if m != nil {
						m.Add(2048)
					}
				}
				got, _ := l.GetOnlineDevice()
				if len(*got) != len(tags) {
					b.Fatal(len(*got))
				}
			}
		})
	}
}

func TestMultiAddressRotation(t *testing.T) {
	for _, kb := range []int{0, 1} {
		Init()
		u := []panel.UserInfo{{Id: 7, Uuid: "a", DeviceLimit: 2}}
		l := AddLimiter("vless", "rotate", u, nil, kb)
		tag := format.UserTag("rotate", "a")
		for i := 0; i < 10; i++ {
			for _, ip := range []string{"192.0.2.1", "192.0.2.2", "192.0.2.2"} {
				_, bad, m := l.CheckDevice(tag, ip, true)
				if bad {
					t.Fatal("reconnect rejected", i)
				}
				if m != nil {
					m.Add(1024)
				}
			}
			online, _ := l.GetOnlineDevice()
			if len(*online) != 2 || (*online)[0].IP == (*online)[1].IP {
				t.Fatal(*online)
			}
			l.SetAliveList(map[int]int{7: 2})
			if _, bad := l.CheckLimit(tag, "192.0.2.3", true); !bad {
				t.Fatal("extra device")
			}
		}
		l.GetOnlineDevice()
		if _, bad := l.CheckLimit(tag, "192.0.2.1", true); !bad {
			t.Fatal("stale address")
		}
	}
}
