package dispatcher

import (
	"context"
	"github.com/wyx2685/v2node/common/probeaudit"
	"testing"
	"time"

	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/common/protocol"
	"github.com/xtls/xray-core/common/session"
)

func TestProbeObserverRequiresAuthenticatedInboundAndPreservesTarget(t *testing.T) {
	d := &DefaultDispatcher{}
	var gotUser, gotSource, gotTarget, gotSniff, gotNetwork string
	var gotPort uint16
	calls := 0
	d.ProbeObservers.Store("node", ProbeObserver(func(user, source, target, sniffed, network string, port uint16, _ time.Time, _ probeaudit.Metadata) {
		calls++
		gotUser, gotSource, gotTarget, gotSniff, gotNetwork, gotPort = user, source, target, sniffed, network, port
	}))
	dest := xnet.TCPDestination(xnet.ParseAddress("198.51.100.2"), xnet.Port(443))
	d.observeProbe(context.Background(), dest, "api.ip.sb", false, nil)
	ctx := session.ContextWithInbound(context.Background(), &session.Inbound{
		Tag: "node", Source: xnet.TCPDestination(xnet.ParseAddress("192.0.2.1"), xnet.Port(1234)),
		User: &protocol.MemoryUser{Email: "node|authenticated"},
	})
	d.observeProbe(ctx, dest, "api.ip.sb", false, nil)
	if calls != 1 || gotUser != "node|authenticated" || gotSource != "192.0.2.1" || gotTarget != "198.51.100.2" || gotSniff != "api.ip.sb" || gotNetwork != "tcp" || gotPort != 443 {
		t.Fatalf("unexpected authenticated evidence: %d %q %q %q %q %q %d", calls, gotUser, gotSource, gotTarget, gotSniff, gotNetwork, gotPort)
	}
	d.observeProbe(ctx, xnet.TCPDestination(xnet.ParseAddress("ordinary.example"), 443), "", false, nil)
	if calls != 1 {
		t.Fatal("unselected target reached the observer")
	}
	v6 := session.ContextWithInbound(context.Background(), &session.Inbound{
		Tag: "node", Source: xnet.TCPDestination(xnet.ParseAddress("2001:db8::1"), xnet.Port(1234)),
		User: &protocol.MemoryUser{Email: "node|authenticated"},
	})
	d.observeProbe(v6, xnet.TCPDestination(xnet.ParseAddress("2001:db8::2"), 443), "api.ip.sb", false, nil)
	if calls != 2 || gotSource != "2001:db8::1" || gotTarget != "2001:db8::2" {
		t.Fatalf("IPv6 address was not normalized: %q %q", gotSource, gotTarget)
	}
	d.ProbeObservers.Delete("node")
	d.observeProbe(ctx, dest, "api.ip.sb", false, nil)
	if calls != 2 {
		t.Fatal("disabled observer received evidence")
	}
}
