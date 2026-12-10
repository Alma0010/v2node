package dispatcher

import (
	"context"
	"testing"
	"time"

	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/common/protocol"
	"github.com/xtls/xray-core/common/session"
)

func TestConnectionEvidenceRequiresAuthenticatedInboundAndCanBeDisabled(t *testing.T) {
	d := &DefaultDispatcher{}
	calls := 0
	d.EvidenceObservers.Store("node", EvidenceObserver(func(user, source string, sourcePort uint16, target, sniffed, network string, targetPort uint16, _ time.Time) {
		calls++
		if user != "node|user" || source != "2001:db8::1" || sourcePort != 54321 || target != "example.org" ||
			sniffed != "" || network != "udp" || targetPort != 53 {
			t.Errorf("incorrect observed connection metadata")
		}
	}))
	dest := xnet.UDPDestination(xnet.ParseAddress("example.org"), 53)
	d.observeProbe(context.Background(), dest, "", false, nil)
	ctx := session.ContextWithInbound(context.Background(), &session.Inbound{Tag: "node",
		Source: xnet.TCPDestination(xnet.ParseAddress("2001:db8::1"), 54321), User: &protocol.MemoryUser{Email: "node|user"}})
	d.observeProbe(ctx, dest, "", false, nil)
	if calls != 1 {
		t.Fatalf("authenticated observation count=%d", calls)
	}
	d.EvidenceObservers.Delete("node")
	d.observeProbe(ctx, dest, "", false, nil)
	if calls != 1 {
		t.Fatal("disabled observer was called")
	}
}
