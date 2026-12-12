package dispatcher

import (
	"context"
	"github.com/xtls/xray-core/common"
	"github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/common/protocol/tls"
	"github.com/xtls/xray-core/common/session"
	"github.com/xtls/xray-core/core"
	"testing"
)

func testHello(ext []byte) []byte {
	b := make([]byte, 39)
	b[0] = 1
	b[4] = 3
	b[5] = 3
	b = append(b, 0, 2, 19, 1, 1, 0, 0, byte(len(ext)))
	b = append(b, ext...)
	b[3] = byte(len(b) - 4)
	return append([]byte{22, 3, 1, 0, byte(len(b))}, b...)
}

var testName = []byte{0, 0, 0, 11, 0, 9, 0, 0, 6, 'a', '.', 't', 'e', 's', 't'}

func BenchmarkDispatchSniff(b *testing.B) {
	ctx := context.WithValue(context.Background(), core.XrayKey(1), new(core.Instance))
	for _, tc := range []struct {
		name    string
		network net.Network
		data    []byte
	}{
		{"TLS", net.Network_TCP, testHello(testName)},
		{"HTTP", net.Network_TCP, []byte("GET / HTTP/1.1\r\nHost: a.test\r\n\r\n")},
		{"UDP", net.Network_UDP, make([]byte, 64)},
		{"ECH", net.Network_TCP, testHello(append(append([]byte{}, testName...), 0xfe, 0x0d, 0, 1, 0))},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				s := NewSniffer(ctx)
				s.SniffMetadata(ctx)
				s.Sniff(ctx, tc.data, tc.network)
			}
		})
	}
}
func BenchmarkTLSParse(b *testing.B) {
	data := testHello(testName)
	for i := 0; i < b.N; i++ {
		if _, err := tls.SniffTLS(data); err != nil {
			b.Fatal(err)
		}
	}
}

func TestECHDestination(t *testing.T) {
	d := new(DefaultDispatcher)
	req := session.SniffingRequest{Enabled: true, OverrideDestinationForProtocol: []string{"tls", "quic"}}
	ech := []byte{0xfe, 0x0d, 0, 1, 0}
	for _, tc := range []struct {
		name     string
		ext      []byte
		override bool
	}{
		{"ordinary", testName, true},
		{"after", append(append([]byte{}, testName...), ech...), false},
		{"before", append(ech, testName...), false},
		{"other", append(append([]byte{}, testName...), 0x1a, 0x1a, 0, 0), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, err := tls.SniffTLS(testHello(tc.ext))
			if err != nil || h.Domain() != "a.test" {
				t.Fatal(err)
			}
			for _, addr := range []string{"203.0.113.1", "original.test"} {
				if d.shouldOverride(context.Background(), h, req, net.TCPDestination(net.ParseAddress(addr), 443)) != tc.override {
					t.Fatal(addr)
				}
			}
		})
	}
	if _, err := tls.SniffTLS(testHello(append(append([]byte{}, testName...), 0xfe, 0x0d, 0, 4, 0))); err == nil {
		t.Fatal("truncated extension")
	}
}

func TestSnifferIndependentRetries(t *testing.T) {
	ctx := context.WithValue(context.Background(), core.XrayKey(1), new(core.Instance))
	a, b := NewSniffer(ctx), NewSniffer(ctx)
	hello := testHello(testName)
	if _, err := a.Sniff(ctx, hello[:2], net.Network_TCP); err != common.ErrNoClue {
		t.Fatal(err)
	}
	if h, err := b.Sniff(ctx, []byte("GET / HTTP/1.1\r\nHost: b.test\r\n\r\n"), net.Network_TCP); err != nil || h.Domain() != "b.test" {
		t.Fatal(err)
	}
	if h, err := a.Sniff(ctx, hello, net.Network_TCP); err != nil || h.Domain() != "a.test" {
		t.Fatal(err)
	}
}
