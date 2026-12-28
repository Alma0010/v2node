package node

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	panel "github.com/wyx2685/v2node/api/v2board"
	"github.com/wyx2685/v2node/conf"
	"github.com/wyx2685/v2node/core"
	"github.com/wyx2685/v2node/limiter"
)

type userSyncPanel struct {
	mu           sync.Mutex
	port         int
	etag         string
	users        []panel.UserInfo
	userTags     []string
	aliveFailure bool
}

func (p *userSyncPanel) setUsers(etag string, users []panel.UserInfo) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.etag = etag
	p.users = users
}

func (p *userSyncPanel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch r.URL.Path {
	case "/api/v2/server/config":
		if r.Header.Get("If-None-Match") == "\"node\"" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", "\"node\"")
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, "{\"protocol\":\"vless\",\"listen_ip\":\"127.0.0.1\",\"server_port\":%d,\"network\":\"tcp\",\"tls\":0,\"base_config\":{\"push_interval\":3600,\"pull_interval\":3600}}", p.port)
	case "/api/v1/server/UniProxy/user":
		tag := r.Header.Get("If-None-Match")
		p.userTags = append(p.userTags, tag)
		if tag == p.etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", p.etag)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(panel.UserListBody{Users: p.users})
	case "/api/v1/server/UniProxy/alivelist":
		if p.aliveFailure {
			w.WriteHeader(520)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{\"alive\":{}}"))
	default:
		http.NotFound(w, r)
	}
}

func newUserSyncController(t *testing.T, users []panel.UserInfo) (*Controller, *userSyncPanel) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	fixture := &userSyncPanel{port: port, etag: "\"first\"", users: users}
	panelServer := httptest.NewServer(fixture)
	t.Cleanup(panelServer.Close)
	retries := 0
	config := &conf.NodeConfig{APIHost: panelServer.URL, NodeID: 1, RetryCount: &retries, TrafficCacheDir: t.TempDir()}
	client, err := panel.New(config)
	if err != nil {
		t.Fatal(err)
	}
	info, err := client.GetNodeInfo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	loopback := "{\"tag\":\"fixture-loopback\",\"protocol\":\"freedom\",\"settings\":{\"finalRules\":[{\"action\":\"allow\",\"ip\":[\"127.0.0.1/32\"]}]}}"
	info.Common.Routes = []panel.Route{{Action: "route_ip", Match: []string{"127.0.0.1/32"}, ActionValue: &loopback}}
	limiter.Init()
	server := core.New(conf.New())
	if err := server.Start([]*panel.NodeInfo{info}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	controller := NewController(client, config, info)
	if err := controller.Start(server); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if !controller.closed {
			_ = controller.Close()
		}
	})
	return controller, fixture
}

func expectCoreUsers(t *testing.T, controller *Controller, count int64) {
	t.Helper()
	manager, err := controller.server.GetUserManager(controller.tag)
	if err != nil {
		t.Fatal(err)
	}
	if got := manager.GetUsersCount(context.Background()); got != count {
		t.Fatalf("core contains %d users; expected %d", got, count)
	}
}

func TestUserSyncStartsEmptyAndAppliesEmptySnapshot(t *testing.T) {
	controller, fixture := newUserSyncController(t, []panel.UserInfo{})
	user := panel.UserInfo{Id: 1, Uuid: "a597054c-b551-4dac-afd9-0c3eb08b753f"}
	expectCoreUsers(t, controller, 0)

	fixture.setUsers("\"add\"", []panel.UserInfo{user})
	if err := controller.nodeInfoMonitor(context.Background()); err != nil {
		t.Fatal(err)
	}
	expectCoreUsers(t, controller, 1)

	fixture.setUsers("\"empty\"", []panel.UserInfo{})
	if err := controller.nodeInfoMonitor(context.Background()); err != nil {
		t.Fatal(err)
	}
	expectCoreUsers(t, controller, 0)
	if len(controller.userList) != 0 {
		t.Fatalf("controller retained removed users: %#v", controller.userList)
	}
	if err := controller.nodeInfoMonitor(context.Background()); err != nil {
		t.Fatal(err)
	}
	expectCoreUsers(t, controller, 0)

	fixture.setUsers("\"readd\"", []panel.UserInfo{user})
	if err := controller.nodeInfoMonitor(context.Background()); err != nil {
		t.Fatal(err)
	}
	expectCoreUsers(t, controller, 1)
}

func TestUserSyncRetriesAfterPartialAdd(t *testing.T) {
	first := panel.UserInfo{Id: 1, Uuid: "a597054c-b551-4dac-afd9-0c3eb08b753f"}
	added := panel.UserInfo{Id: 2, Uuid: "3572779d-0e67-4f92-9a82-9c2c6a0ce630"}
	conflict := panel.UserInfo{Id: 3, Uuid: "912e88de-04e8-4123-a965-2b3d39b105a1"}
	controller, fixture := newUserSyncController(t, []panel.UserInfo{first})
	if _, err := controller.server.AddUsers(&core.AddUsersParams{
		Tag: controller.tag, NodeInfo: controller.info, Users: []panel.UserInfo{conflict},
	}); err != nil {
		t.Fatal(err)
	}

	fixture.setUsers("\"new\"", []panel.UserInfo{first, added, conflict})
	if err := controller.nodeInfoMonitor(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(controller.userList) != 2 {
		t.Fatalf("partially applied state not recorded: %#v", controller.userList)
	}
	expectCoreUsers(t, controller, 3)

	if count, err := controller.server.DelUsers([]panel.UserInfo{conflict}, controller.tag, controller.info); err != nil || count != 1 {
		t.Fatalf("remove test conflict: count=%d, error=%v", count, err)
	}
	if err := controller.nodeInfoMonitor(context.Background()); err != nil {
		t.Fatal(err)
	}
	expectCoreUsers(t, controller, 3)
	if len(controller.userList) != 3 {
		t.Fatalf("retry did not apply entire snapshot: %#v", controller.userList)
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if len(fixture.userTags) != 3 || fixture.userTags[1] != "\"first\"" || fixture.userTags[2] != "\"first\"" {
		t.Fatalf("failed update advanced ETag: %v", fixture.userTags)
	}
}

func TestUserSyncRetriesAfterPartialDelete(t *testing.T) {
	first := panel.UserInfo{Id: 1, Uuid: "a597054c-b551-4dac-afd9-0c3eb08b753f"}
	second := panel.UserInfo{Id: 2, Uuid: "3572779d-0e67-4f92-9a82-9c2c6a0ce630"}
	controller, fixture := newUserSyncController(t, []panel.UserInfo{first, second})
	if count, err := controller.server.DelUsers([]panel.UserInfo{second}, controller.tag, controller.info); err != nil || count != 1 {
		t.Fatalf("prepare missing user: count=%d, error=%v", count, err)
	}
	updatedFirst := first
	updatedFirst.Id = 9
	fixture.setUsers("\"new\"", []panel.UserInfo{updatedFirst})
	if err := controller.nodeInfoMonitor(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(controller.userList) != 1 || controller.userList[0].Uuid != second.Uuid {
		t.Fatalf("partial deletion not recorded: %#v", controller.userList)
	}
	expectCoreUsers(t, controller, 0)

	if _, err := controller.server.AddUsers(&core.AddUsersParams{
		Tag: controller.tag, NodeInfo: controller.info, Users: []panel.UserInfo{second},
	}); err != nil {
		t.Fatal(err)
	}
	if err := controller.nodeInfoMonitor(context.Background()); err != nil {
		t.Fatal(err)
	}
	expectCoreUsers(t, controller, 1)
	if len(controller.userList) != 1 || controller.userList[0].Id != updatedFirst.Id {
		t.Fatalf("retry did not apply changed user ID: %#v", controller.userList)
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if len(fixture.userTags) != 3 || fixture.userTags[1] != "\"first\"" || fixture.userTags[2] != "\"first\"" {
		t.Fatalf("failed deletion advanced ETag: %v", fixture.userTags)
	}
}

func TestUserSyncDuringAliveOutage(t *testing.T) {
	c, p := newUserSyncController(t, []panel.UserInfo{{Id: 1, Uuid: "11111111-1111-4111-8111-111111111111"}})
	p.mu.Lock()
	p.aliveFailure = true
	p.mu.Unlock()
	p.setUsers("\"removed\"", []panel.UserInfo{})
	if err := c.nodeInfoMonitor(context.Background()); err != nil {
		t.Fatal(err)
	}
	expectCoreUsers(t, c, 0)
}
