package core

import (
	"testing"

	"github.com/wyx2685/v2node/conf"
)

func TestProbeIdentityResolutionDoesNotBlockUserRefresh(t *testing.T) {
	server := New(conf.New())
	server.users.uidMap["tag|fixture"] = 7
	server.users.mapLock.Lock()
	if got := server.ResolveProbeUser("tag|fixture"); got != 0 {
		server.users.mapLock.Unlock()
		t.Fatalf("locked map should skip best-effort observation, got %d", got)
	}
	server.users.mapLock.Unlock()
	if got := server.ResolveProbeUser("tag|fixture"); got != 7 {
		t.Fatalf("mapped user=%d", got)
	}
}
