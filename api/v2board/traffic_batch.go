package panel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
)

// TrafficBatchSupported checks the existing user endpoint. Legacy panels return
// their ordinary user list; an error or an unknown response is not a downgrade.
func (c *Client) TrafficBatchSupported(ctx context.Context) (bool, error) {
	r, err := c.trafficClient.R().
		SetContext(ctx).
		SetQueryParam("traffic_batch_capability", "1").
		SetResponseBodyLimit(16 * 1024 * 1024).
		Get("/api/v1/server/UniProxy/user")
	if err != nil {
		return false, safeTrafficError(err)
	}
	if r == nil || r.StatusCode() != 200 {
		if r == nil {
			return false, errors.New("empty traffic capability response")
		}
		return false, fmt.Errorf("traffic capability HTTP %d", r.StatusCode())
	}
	var result struct {
		Version int             `json:"traffic_batch_version"`
		Users   json.RawMessage `json:"users"`
	}
	if err := json.Unmarshal(r.Body(), &result); err != nil {
		return false, fmt.Errorf("invalid traffic capability response: %w", err)
	}
	if result.Version == 1 {
		return true, nil
	}
	if len(result.Users) > 0 && result.Users[0] == '[' {
		var users []json.RawMessage
		if err := json.Unmarshal(result.Users, &users); err == nil && users != nil {
			return false, nil
		}
	}
	return false, errors.New("unrecognized traffic capability response")
}

func (c *Client) ReportTrafficBatch(ctx context.Context, id string, body []byte) error {
	r, err := c.trafficClient.R().
		SetContext(ctx).
		SetHeader("Content-Type", "application/json").
		SetHeader("X-V2Node-Traffic-Version", "1").
		SetHeader("X-V2Node-Batch-ID", id).
		SetBody(body).
		Post("/api/v1/server/UniProxy/pushBatch")
	if err != nil {
		return safeTrafficError(err)
	}
	if r == nil || r.StatusCode() != 200 {
		if r == nil {
			return errors.New("empty traffic batch response")
		}
		return fmt.Errorf("traffic batch HTTP %d", r.StatusCode())
	}
	var ack struct {
		Data    bool   `json:"data"`
		Version int    `json:"traffic_batch_version"`
		ID      string `json:"batch_id"`
	}
	if err := json.Unmarshal(r.Body(), &ack); err != nil || !ack.Data || ack.Version != 1 || ack.ID != id {
		return errors.New("traffic batch acknowledgement is invalid")
	}
	return nil
}

// ReportLegacyTraffic never retries. Its caller stages the batch as unconfirmed
// before the request so that an uncertain acknowledgement is not replayed.
func (c *Client) ReportLegacyTraffic(ctx context.Context, body []byte) error {
	r, err := c.trafficClient.R().
		SetContext(ctx).
		SetHeader("Content-Type", "application/json").
		SetBody(body).
		Post("/api/v1/server/UniProxy/push")
	if err != nil {
		return safeTrafficError(err)
	}
	if r == nil || r.StatusCode() != 200 {
		if r == nil {
			return errors.New("empty legacy traffic response")
		}
		return fmt.Errorf("legacy traffic HTTP %d", r.StatusCode())
	}
	var ack struct {
		Data bool `json:"data"`
	}
	if err := json.Unmarshal(r.Body(), &ack); err != nil || !ack.Data {
		return errors.New("legacy traffic acknowledgement is invalid")
	}
	return nil
}

func safeTrafficError(err error) error {
	var u *url.Error
	if errors.As(err, &u) {
		return fmt.Errorf("traffic panel request failed: %w", u.Err)
	}
	return err
}
