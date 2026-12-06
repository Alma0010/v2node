package core

import (
	"net"
	"testing"

	panel "github.com/wyx2685/v2node/api/v2board"
	"github.com/wyx2685/v2node/common/counter"
	"github.com/wyx2685/v2node/common/format"
	"github.com/wyx2685/v2node/conf"
	"github.com/wyx2685/v2node/limiter"
)

func TestRemovedUserTrafficSurvivesAndKeepsUserIdentity(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	info := &panel.NodeInfo{Id: 1, Type: "vless", Tag: "retired-test", Common: &panel.CommonNode{
		ListenIP: "127.0.0.1", ServerPort: port, Network: "tcp",
	}}
	user := panel.UserInfo{Id: 7, Uuid: "a597054c-b551-4dac-afd9-0c3eb08b753f"}
	limiter.Init()
	server := New(conf.New())
	if err := server.Start([]*panel.NodeInfo{info}); err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	if err := server.AddNode(info.Tag, info); err != nil {
		t.Fatal(err)
	}
	if _, err := server.AddUsers(&AddUsersParams{Tag: info.Tag, NodeInfo: info, Users: []panel.UserInfo{user}}); err != nil {
		t.Fatal(err)
	}
	email := format.UserTag(info.Tag, user.Uuid)
	counters := counter.NewTrafficCounter()
	server.dispatcher.Counter.Store(info.Tag, counters)
	previous := counters.GetCounter(email)
	previous.UpCounter.Add(10)
	if n, err := server.DelUsers([]panel.UserInfo{user}, info.Tag, info); err != nil || n != 1 {
		t.Fatalf("remove user: %d, %v", n, err)
	}
	previous.DownCounter.Add(20)
	// A connection that had already authenticated can create a counter while
	// deletion is in progress; it still belongs to the old account.
	late := counters.GetCounter(email)
	late.UpCounter.Add(5)
	replacement := user
	replacement.Id = 10
	if _, err := server.AddUsers(&AddUsersParams{Tag: info.Tag, NodeInfo: info, Users: []panel.UserInfo{replacement}}); err != nil {
		t.Fatal(err)
	}
	counters.GetCounter(email).UpCounter.Add(3)
	rows, err := server.GetUserTrafficSlice(info.Tag, 0)
	if err != nil {
		t.Fatal(err)
	}
	totals := map[int][2]int64{}
	for _, row := range rows {
		totals[row.UID] = [2]int64{row.Upload, row.Download}
	}
	if totals[7] != [2]int64{15, 20} || totals[10] != [2]int64{3, 0} {
		t.Fatalf("removed user traffic or identity changed: %#v", totals)
	}
	previous.UpCounter.Add(1)
	rows, err = server.GetUserTrafficSlice(info.Tag, 1000)
	if err != nil || len(rows) != 1 || rows[0].UID != 7 || rows[0].Upload != 1 {
		t.Fatalf("retired traffic should be flushed below the normal threshold: %#v, %v", rows, err)
	}
}
