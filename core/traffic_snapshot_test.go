package core

import (
	"errors"
	"sync"
	"testing"

	panel "github.com/wyx2685/v2node/api/v2board"
	"github.com/wyx2685/v2node/common/counter"
	"github.com/wyx2685/v2node/core/app/dispatcher"
)

func TestTrafficIsAcknowledgedOnlyAfterPersistence(t *testing.T) {
	server := New(nil)
	server.dispatcher = &dispatcher.DefaultDispatcher{}
	server.users.uidMap["test-user"] = 7
	traffic := counter.NewTrafficCounter()
	server.dispatcher.Counter.Store("test-node", traffic)
	traffic.Tx("test-user", 600)
	traffic.Rx("test-user", 400)
	_, err := server.CollectUserTraffic("test-node", 0, func([]panel.UserTraffic) error {
		return errors.New("simulated disk failure")
	})
	if err == nil {
		t.Fatal("persistence error not returned")
	}
	rows, err := server.CollectUserTraffic("test-node", 0, func(rows []panel.UserTraffic) error {
		if len(rows) != 1 || rows[0].Upload != 600 || rows[0].Download != 400 {
			t.Fatalf("unpersisted traffic was lost: %#v", rows)
		}
		traffic.Tx("test-user", 20)
		traffic.Rx("test-user", 30)
		return nil
	})
	if err != nil || len(rows) != 1 {
		t.Fatalf("persist snapshot: %#v, %v", rows, err)
	}
	rows, err = server.GetUserTrafficSlice("test-node", 0)
	if err != nil || len(rows) != 1 || rows[0].Upload != 20 || rows[0].Download != 30 {
		t.Fatalf("concurrent traffic after snapshot was lost: %#v, %v", rows, err)
	}
}

func TestTrafficSnapshotDoesNotLoseConcurrentWrites(t *testing.T) {
	const (
		tag        = "test-node"
		user       = "test-user"
		writers    = 4
		iterations = 50000
	)
	server := New(nil)
	server.dispatcher = &dispatcher.DefaultDispatcher{}
	server.users.uidMap[user] = 7
	traffic := counter.NewTrafficCounter()
	server.dispatcher.Counter.Store(tag, traffic)

	var workers sync.WaitGroup
	workers.Add(writers)
	for i := 0; i < writers; i++ {
		go func() {
			defer workers.Done()
			for j := 0; j < iterations; j++ {
				traffic.Tx(user, 1)
				traffic.Rx(user, 2)
			}
		}()
	}
	done := make(chan struct{})
	go func() {
		workers.Wait()
		close(done)
	}()
	var upload, download int64
	for {
		rows, err := server.GetUserTrafficSlice(tag, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.UID != 7 {
				t.Fatalf("unexpected user ID %d", row.UID)
			}
			upload += row.Upload
			download += row.Download
		}
		select {
		case <-done:
			rows, err = server.GetUserTrafficSlice(tag, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range rows {
				upload += row.Upload
				download += row.Download
			}
			if upload != writers*iterations || download != 2*writers*iterations {
				t.Fatalf("traffic lost: upload=%d download=%d", upload, download)
			}
			return
		default:
		}
	}
}

func TestTrafficSnapshotRetainsBelowThreshold(t *testing.T) {
	server := New(nil)
	server.dispatcher = &dispatcher.DefaultDispatcher{}
	server.users.uidMap["test-user"] = 7
	traffic := counter.NewTrafficCounter()
	server.dispatcher.Counter.Store("test-node", traffic)
	traffic.Tx("test-user", 600)
	traffic.Rx("test-user", 400)
	rows, err := server.GetUserTrafficSlice("test-node", 1)
	if err != nil || len(rows) != 0 {
		t.Fatalf("threshold unexpectedly drained: %#v, %v", rows, err)
	}
	traffic.Rx("test-user", 1)
	rows, err = server.GetUserTrafficSlice("test-node", 1)
	if err != nil || len(rows) != 1 || rows[0].Upload != 600 || rows[0].Download != 401 {
		t.Fatalf("traffic not retained until threshold: %#v, %v", rows, err)
	}
}
