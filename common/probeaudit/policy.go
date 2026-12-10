package probeaudit

import (
	"errors"
	"net/netip"
	"regexp"
	"strings"
)

// Policy is an immutable, validated snapshot supplied by the panel. It is
// scoped to one controller so the two panel installations cannot share rules.
type Policy struct {
	Version  int            `json:"version"`
	Revision uint64         `json:"revision"`
	Targets  []PolicyTarget `json:"targets"`
	IPs      []PolicyIP     `json:"ips"`
	Rules    []PolicyRule   `json:"rules"`
	targets  map[string]bool
	ips      map[netip.Addr]uint16
}

type PolicyTarget struct {
	Host string `json:"host"`
	Echo bool   `json:"echo"`
}

type PolicyIP struct {
	IP   string `json:"ip"`
	Port uint16 `json:"port"`
}

type PolicyRule struct {
	ID           string `json:"id"`
	ClientDigest string `json:"client_digest,omitempty"`
	OuterJA4     string `json:"outer_ja4,omitempty"`
	InnerJA4     string `json:"inner_ja4,omitempty"`
}

var (
	policyIDPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	policyHashPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
	policyJA4Pattern  = regexp.MustCompile(`^[tqd][0-9a-z]{9}_[0-9a-f]{12}_[0-9a-f]{12}$`)
	policyHostPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)*$`)
)

// CompilePolicy validates the entire snapshot before it can be published.
// Callers must not mutate the input or resulting policy after publication.
func CompilePolicy(input Policy) (*Policy, error) {
	if input.Version != 2 || len(input.Targets) > 32 || len(input.IPs) > 16 || len(input.Rules) > 16 {
		return nil, errors.New("invalid probe policy limits")
	}
	p := &Policy{Version: input.Version, Revision: input.Revision, targets: make(map[string]bool), ips: make(map[netip.Addr]uint16)}
	p.Targets = append([]PolicyTarget(nil), input.Targets...)
	p.IPs = append([]PolicyIP(nil), input.IPs...)
	p.Rules = append([]PolicyRule(nil), input.Rules...)
	for _, item := range p.Targets {
		if len(item.Host) > 253 || item.Host != strings.ToLower(item.Host) || !strings.Contains(item.Host, ".") ||
			!policyHostPattern.MatchString(item.Host) {
			return nil, errors.New("invalid probe target")
		}
		if _, duplicate := p.targets[item.Host]; duplicate {
			return nil, errors.New("duplicate probe target")
		}
		p.targets[item.Host] = item.Echo
	}
	for _, item := range p.IPs {
		ip, err := netip.ParseAddr(item.IP)
		if err != nil || item.Port == 0 || ip.Unmap().String() != item.IP || ip.IsUnspecified() {
			return nil, errors.New("invalid probe IP target")
		}
		if _, duplicate := p.ips[ip.Unmap()]; duplicate {
			return nil, errors.New("duplicate probe IP target")
		}
		p.ips[ip.Unmap()] = item.Port
	}
	ids := make(map[string]bool)
	for _, rule := range p.Rules {
		if !policyIDPattern.MatchString(rule.ID) || ids[rule.ID] ||
			(rule.ClientDigest != "" && !policyHashPattern.MatchString(rule.ClientDigest)) ||
			(rule.OuterJA4 != "" && !policyJA4Pattern.MatchString(rule.OuterJA4)) ||
			(rule.InnerJA4 != "" && !policyJA4Pattern.MatchString(rule.InnerJA4)) {
			return nil, errors.New("invalid probe fingerprint rule")
		}
		features := 0
		for _, value := range []string{rule.ClientDigest, rule.OuterJA4, rule.InnerJA4} {
			if value != "" {
				features++
			}
		}
		if features < 2 {
			return nil, errors.New("probe rule needs at least two signals")
		}
		ids[rule.ID] = true
	}
	return p, nil
}

func (p *Policy) Target(requested, sniffed string, port uint16) (string, string) {
	if p == nil || port == 0 {
		return "", ""
	}
	normalize := func(value string) string {
		return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(value)), ".")
	}
	requested = strings.TrimSpace(requested)
	if ip, err := netip.ParseAddr(requested); err == nil {
		if host := normalize(sniffed); host != "" {
			if _, ok := p.targets[host]; ok {
				return host, "sniffed"
			}
		}
		if p.ips[ip.Unmap()] == port {
			return ip.Unmap().String(), "requested_ip"
		}
		return "", ""
	}
	host := normalize(requested)
	if _, ok := p.targets[host]; ok {
		return host, "requested"
	}
	return "", ""
}

func (p *Policy) Match(clientDigest, outerJA4, innerJA4 string) []string {
	if p == nil {
		return nil
	}
	var result []string
	for _, r := range p.Rules {
		if (r.ClientDigest == "" || r.ClientDigest == clientDigest) &&
			(r.OuterJA4 == "" || r.OuterJA4 == outerJA4) &&
			(r.InnerJA4 == "" || r.InnerJA4 == innerJA4) {
			result = append(result, r.ID)
		}
	}
	return result
}

// NeedsInner avoids parsing unrelated traffic unless the known outer signals
// already match a rule requiring an inner fingerprint.
func (p *Policy) NeedsInner(clientDigest, outerJA4 string) bool {
	if p == nil {
		return false
	}
	for _, r := range p.Rules {
		if r.InnerJA4 != "" && (r.ClientDigest == "" || r.ClientDigest == clientDigest) &&
			(r.OuterJA4 == "" || r.OuterJA4 == outerJA4) {
			return true
		}
	}
	return false
}

func (p *Policy) NeedsOuter(clientDigest string) bool {
	if p == nil {
		return false
	}
	for _, r := range p.Rules {
		if r.OuterJA4 != "" && (r.ClientDigest == "" || r.ClientDigest == clientDigest) {
			return true
		}
	}
	return false
}
