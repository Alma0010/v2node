package panel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

type ProbeObservation struct {
	ID              string   `json:"id"`
	UID             int      `json:"uid"`
	SourceIP        string   `json:"source_ip"`
	Target          string   `json:"target"`
	TargetSource    string   `json:"target_source"`
	Network         string   `json:"network"`
	Port            uint16   `json:"port"`
	RequestedByIP   bool     `json:"requested_by_ip"`
	DestinationIP   string   `json:"destination_ip,omitempty"`
	ObservedAtMS    int64    `json:"observed_at_ms"`
	TLSConnectionID string   `json:"tls_connection_id,omitempty"`
	TLSHelloHash    string   `json:"tls_hello_hash,omitempty"`
	TLSHelloLimited bool     `json:"tls_hello_limited,omitempty"`
	ClientName      string   `json:"client_name,omitempty"`
	AnyTLS0011      bool     `json:"anytls_0011,omitempty"`
	OuterJA4Match   bool     `json:"outer_ja4_match,omitempty"`
	InnerJA4Match   bool     `json:"inner_ja4_match,omitempty"`
	PolicyRevision  *uint64  `json:"policy_revision,omitempty"`
	ClientDigest    string   `json:"client_digest,omitempty"`
	OuterJA4        string   `json:"outer_ja4,omitempty"`
	InnerJA4        string   `json:"inner_ja4,omitempty"`
	MatchedRules    []string `json:"matched_rules,omitempty"`
}

func (c *Client) ReportProbeObservations(ctx context.Context, batchID string, observations []ProbeObservation) error {
	r, err := c.trafficClient.R().SetContext(ctx).
		SetHeader("Content-Type", "application/json").
		SetHeader("X-V2Node-Probe-Version", "1").
		SetHeader("X-V2Node-Probe-Batch", batchID).
		SetBody(map[string]any{"observations": observations}).
		SetResponseBodyLimit(1024 * 16).
		Post("/api/v1/server/UniProxy/probeAudit")
	if err != nil {
		return safeTrafficError(err)
	}
	if r == nil {
		return errors.New("empty probe observation response")
	}
	if r.StatusCode() != 200 {
		return fmt.Errorf("probe observation HTTP %d", r.StatusCode())
	}
	var ack struct {
		Data    bool   `json:"data"`
		Version int    `json:"probe_version"`
		Batch   string `json:"batch_id"`
	}
	if err := json.Unmarshal(r.Body(), &ack); err != nil || !ack.Data || ack.Version != 1 || ack.Batch != batchID {
		return errors.New("invalid probe observation acknowledgement")
	}
	return nil
}
