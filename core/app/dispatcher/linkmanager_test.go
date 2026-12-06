package dispatcher

import (
	"testing"

	"github.com/xtls/xray-core/common/buf"
)

func TestClosedLinkManagerRejectsNewLinks(t *testing.T) {
	manager := &LinkManager{links: make(map[*ManagedWriter]buf.Reader)}
	manager.CloseAll()
	if !manager.IsClosed() || manager.AddLink(&ManagedWriter{}, nil) {
		t.Fatal("closed link manager accepted a new connection")
	}
}
