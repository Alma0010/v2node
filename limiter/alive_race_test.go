package limiter

import (
	"sync"
	"testing"

	panel "github.com/wyx2685/v2node/api/v2board"
	"github.com/wyx2685/v2node/common/format"
)

func TestConcurrentAliveSnapshotUpdates(t *testing.T) {
	Init()
	user := panel.UserInfo{Id: 1, Uuid: "test-user", DeviceLimit: 2}
	l := AddLimiter("vless", "test", []panel.UserInfo{user}, map[int]int{})
	tag := format.UserTag("test", user.Uuid)
	var workers sync.WaitGroup
	workers.Add(2)
	go func() {
		defer workers.Done()
		for i := 0; i < 2000; i++ {
			l.SetAliveList(map[int]int{1: i % 2})
			l.UpdateUser("test", nil, []panel.UserInfo{user}, nil)
			l.UpdateUser("test", []panel.UserInfo{user}, nil, nil)
		}
	}()
	go func() {
		defer workers.Done()
		for i := 0; i < 2000; i++ {
			l.CheckLimit(tag, "192.0.2.1", true)
		}
	}()
	workers.Wait()
}
