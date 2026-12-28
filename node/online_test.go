package node

import (
	"context"
	"encoding/json"
	"errors"
	panel "github.com/wyx2685/v2node/api/v2board"
	"github.com/wyx2685/v2node/common/format"
	"github.com/wyx2685/v2node/conf"
	"github.com/wyx2685/v2node/limiter"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestOnlineRetry(t *testing.T) {
	reports := make(chan map[int][]string, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data map[int][]string
		if json.NewDecoder(r.Body).Decode(&data) != nil {
			t.Error("invalid body")
		}
		reports <- data
		switch len(reports) {
		case 1:
			w.WriteHeader(520)
		case 2:
			w.Write([]byte(`{"data":false}`))
			return
		case 4:
			w.Write([]byte("html"))
			return
		}
		w.Write([]byte(`{"data":true}`))
	}))
	defer server.Close()
	client, err := panel.New(&conf.NodeConfig{APIHost: server.URL, NodeID: 1})
	if err != nil {
		t.Fatal(err)
	}
	c := Controller{apiClient: client, info: &panel.NodeInfo{PushInterval: time.Minute}}
	now := time.Now()
	send := func(ip string, fail bool) {
		t.Helper()
		var list []panel.OnlineUser
		if ip != "" {
			list = append(list, panel.OnlineUser{UID: 1, IP: ip})
		}
		if err := c.reportOnline(context.Background(), list, now); (err != nil) != fail {
			t.Fatalf("unexpected report result %v", err)
		}
		now = now.Add(time.Minute)
	}
	send("192.0.2.1", true)
	send("", true)
	send("192.0.2.2", false)
	send("", true)
	send("", false)
	send("", false)
	if len(reports) != 5 || len(c.reported) != 0 {
		t.Fatal("retry state")
	}
	for _, ip := range []string{"192.0.2.1", "", "192.0.2.2", "", ""} {
		got := (<-reports)[1]
		if got == nil || ip == "" && len(got) != 0 || ip != "" && (len(got) != 1 || got[0] != ip) {
			t.Fatal(got)
		}
	}
}
func TestStaleCounts(t *testing.T) {
	limiter.Init()
	c := Controller{info: &panel.NodeInfo{PullInterval: time.Minute}, limiter: limiter.AddLimiter("vless", "case", []panel.UserInfo{{Id: 1, Uuid: "a", DeviceLimit: 1}}, nil)}
	now := time.Now()
	c.applyAlive(map[int]int{1: 1}, nil, now)
	for _, i := range []int{1, 2, 3} {
		c.applyAlive(nil, errors.New("520"), now.Add(time.Duration(i)*time.Minute))
		if _, blocked := c.limiter.CheckLimit(format.UserTag("case", "a"), "192.0.2.1", true); blocked != (i < 3) {
			t.Fatal(i)
		}
	}
}
