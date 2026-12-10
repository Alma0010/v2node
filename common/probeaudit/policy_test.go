package probeaudit

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func testPolicy() Policy {
	sum := sha256.Sum256([]byte("sing-anytls/0.0.11"))
	return Policy{Version: 2, Revision: 7,
		Targets: []PolicyTarget{{Host: "api.ip.sb", Echo: true}, {Host: "twitter.com"}},
		IPs:     []PolicyIP{{IP: "192.0.2.1", Port: 80}},
		Rules:   []PolicyRule{{ID: "example", ClientDigest: hex.EncodeToString(sum[:]), OuterJA4: ExampleOuterJA4, InnerJA4: ExampleInnerJA4}},
	}
}

func TestPolicySelectionAndRuleMatching(t *testing.T) {
	input := testPolicy()
	p, err := CompilePolicy(input)
	if err != nil {
		t.Fatal(err)
	}
	input.Targets[0].Host = "mutated.example"
	for _, tc := range []struct {
		requested, sniffed string
		port               uint16
		host, source       string
	}{
		{"API.IP.SB.", "", 443, "api.ip.sb", "requested"},
		{"192.0.2.2", "api.ip.sb", 443, "api.ip.sb", "sniffed"},
		{"192.0.2.1", "", 80, "192.0.2.1", "requested_ip"},
		{"192.0.2.1", "", 81, "", ""},
		{"other.example", "", 443, "", ""},
	} {
		host, source := p.Target(tc.requested, tc.sniffed, tc.port)
		if host != tc.host || source != tc.source {
			t.Fatalf("target %q: got %q %q", tc.requested, host, source)
		}
	}
	sum := sha256.Sum256([]byte("sing-anytls/0.0.11"))
	client := hex.EncodeToString(sum[:])
	if got := p.Match(client, ExampleOuterJA4, ExampleInnerJA4); len(got) != 1 || got[0] != "example" {
		t.Fatalf("match: %v", got)
	}
	if got := p.Match(client, ExampleOuterJA4, ""); len(got) != 0 {
		t.Fatalf("incomplete input matched: %v", got)
	}
	if got := p.Match(strings.Repeat("f", 64), ExampleOuterJA4, ExampleInnerJA4); len(got) != 0 {
		t.Fatalf("wrong client matched: %v", got)
	}
}

func TestPolicyRejectsMalformedAndAmbiguousRules(t *testing.T) {
	tests := map[string]func(*Policy){
		"version":      func(p *Policy) { p.Version = 3 },
		"wildcard":     func(p *Policy) { p.Targets[0].Host = "*.example.com" },
		"duplicate":    func(p *Policy) { p.Targets = append(p.Targets, p.Targets[0]) },
		"bad IP":       func(p *Policy) { p.IPs[0].IP = "not-an-ip" },
		"bad JA4":      func(p *Policy) { p.Rules[0].OuterJA4 = "not-ja4" },
		"weak rule":    func(p *Policy) { p.Rules[0].OuterJA4 = ""; p.Rules[0].InnerJA4 = "" },
		"duplicate id": func(p *Policy) { p.Rules = append(p.Rules, p.Rules[0]) },
		"too many":     func(p *Policy) { p.Rules = make([]PolicyRule, 17) },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			p := testPolicy()
			mutate(&p)
			if _, err := CompilePolicy(p); err == nil {
				t.Fatal("invalid policy accepted")
			}
		})
	}
}
