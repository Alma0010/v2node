package panel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"

	"github.com/wyx2685/v2node/common/probeaudit"
)

type ConnectionEvidencePolicy struct {
	Version                 int                `json:"version"`
	Enabled                 bool               `json:"enabled"`
	Ticket                  string             `json:"ticket"`
	ProbeFingerprintVersion int                `json:"probe_fingerprint_version,omitempty"`
	ProbePolicy             *probeaudit.Policy `json:"probe_policy,omitempty"`
	ProbePolicyUnavailable  bool               `json:"probe_policy_unavailable,omitempty"`
}

// Evidence policy is separate from node configuration, so enabling it does
// not change the node configuration ETag or force a proxy reload.
func (c *Client) GetConnectionEvidencePolicy(ctx context.Context) (ConnectionEvidencePolicy, error) {
	var policy ConnectionEvidencePolicy
	if !evidenceTransportAllowed(c.APIHost) {
		return policy, errors.New("connection evidence requires HTTPS")
	}
	r, err := c.evidenceClient.R().SetContext(ctx).SetHeader("X-V2Node-Token", c.Token).
		SetHeader("X-V2Node-Probe-Policy", "2").SetResponseBodyLimit(16384).
		Get("/api/v1/server/UniProxy/connectionEvidencePolicy")
	if err != nil {
		return policy, safeTrafficError(err)
	}
	if r == nil || r.StatusCode() != 200 {
		return policy, errors.New("connection evidence policy unavailable")
	}
	if err := json.Unmarshal(r.Body(), &policy); err != nil || policy.Version != 1 || (policy.Enabled && policy.Ticket == "") {
		return ConnectionEvidencePolicy{}, errors.New("invalid connection evidence policy")
	}
	return policy, nil
}

func (c *Client) ReportConnectionEvidence(ctx context.Context, batchID, ticket string, body []byte) error {
	if !evidenceTransportAllowed(c.APIHost) {
		return errors.New("connection evidence requires HTTPS")
	}
	r, err := c.evidenceClient.R().SetContext(ctx).
		SetHeader("Content-Type", "application/json").
		SetHeader("X-V2Node-Evidence-Version", "1").
		SetHeader("X-V2Node-Evidence-Batch", batchID).
		SetHeader("X-V2Node-Evidence-Ticket", ticket).
		SetBody(body).SetResponseBodyLimit(4096).
		Post("/api/v1/server/UniProxy/connectionEvidence")
	if err != nil {
		return safeTrafficError(err)
	}
	if r == nil {
		return errors.New("empty connection evidence response")
	}
	if r.StatusCode() != 200 {
		return fmt.Errorf("connection evidence HTTP %d", r.StatusCode())
	}
	var ack struct {
		Data    bool   `json:"data"`
		Version int    `json:"version"`
		BatchID string `json:"batch_id"`
	}
	if err := json.Unmarshal(r.Body(), &ack); err != nil || !ack.Data || ack.Version != 1 || ack.BatchID != batchID {
		return errors.New("invalid connection evidence acknowledgement")
	}
	return nil
}

func evidenceTransportAllowed(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Hostname() == "" {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	if u.Scheme != "http" {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return ip != nil && ip.IsLoopback()
}

func (c *Client) CloseConnectionEvidence() { c.evidenceClient.GetClient().CloseIdleConnections() }
