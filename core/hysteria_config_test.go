package core

import (
	"testing"

	panel "github.com/wyx2685/v2node/api/v2board"
	coreConf "github.com/xtls/xray-core/infra/conf"
)

func TestHysteria2BandwidthPolicy(t *testing.T) {
	for _, tc := range []struct {
		name     string
		ignore   bool
		up, down int
		want     string
	}{
		{"negotiate-with-client", false, 0, 0, ""},
		{"configured-rates", false, 40, 50, "force-brutal"},
		{"ignore-client-rate", true, 0, 0, "bbr"},
		{"ignore-client-with-configured-rates", true, 40, 50, "bbr"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := &panel.NodeInfo{Common: &panel.CommonNode{
				Ignore_Client_Bandwidth: tc.ignore,
				UpMbps:                  tc.up,
				DownMbps:                tc.down,
			}}
			inbound := new(coreConf.InboundDetourConfig)
			if err := buildHysteria2(node, inbound); err != nil {
				t.Fatal(err)
			}
			mask := inbound.StreamSetting.FinalMask
			if mask == nil {
				t.Fatal("missing HY2 transport configuration")
			}
			if tc.want == "" {
				if mask.QuicParams != nil {
					t.Fatalf("expected client negotiation, got %+v", mask.QuicParams)
				}
				return
			}
			if mask.QuicParams == nil || mask.QuicParams.Congestion != tc.want {
				t.Fatalf("expected congestion %q, got %+v", tc.want, mask.QuicParams)
			}
		})
	}
}
