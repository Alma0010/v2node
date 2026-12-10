package node

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	log "github.com/sirupsen/logrus"
	panel "github.com/wyx2685/v2node/api/v2board"
	"github.com/wyx2685/v2node/common/evidencelog"
	"github.com/wyx2685/v2node/common/probeaudit"
)

const evidenceQueueLimit = 8192
const evidenceBatchLimit = 512

type evidenceBatch struct {
	id      string
	body    []byte
	records []evidencelog.Record
	stats   evidencelog.Stats
}

func (c *Controller) applyProbePolicy(policy panel.ConnectionEvidencePolicy) {
	c.probeFingerprintEnabled.Store(policy.ProbeFingerprintVersion == 1)
	if policy.ProbePolicy != nil && policy.ProbeFingerprintVersion == 1 {
		compiled, err := probeaudit.CompilePolicy(*policy.ProbePolicy)
		if err != nil {
			log.WithField("tag", c.tag).Warn("Invalid probe policy; retaining previous policy")
		} else {
			c.probePolicy.Store(compiled)
		}
	} else if !policy.ProbePolicyUnavailable || policy.ProbeFingerprintVersion != 1 {
		// Older or disabled panels retain the legacy, bounded behavior.
		c.probePolicy.Store(nil)
	}
}

func makeEvidenceBatch(c *evidencelog.Collector, records []evidencelog.Record) (*evidenceBatch, error) {
	stats := c.Stats()
	body, err := json.Marshal(struct {
		Version  int                  `json:"version"`
		Instance string               `json:"instance"`
		SentAtMS int64                `json:"sent_at_ms"`
		Records  []evidencelog.Record `json:"records"`
		Stats    evidencelog.Stats    `json:"stats"`
	}{Version: 1, Instance: c.Instance(), SentAtMS: time.Now().UnixMilli(), Records: records, Stats: stats})
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(body)
	return &evidenceBatch{id: hex.EncodeToString(digest[:]), body: body, records: records, stats: stats}, nil
}

// This worker is separate from traffic accounting and never writes to a node
// disk. Policy and report failures are isolated from proxy forwarding.
func (c *Controller) startConnectionEvidenceControl() {
	ctx, cancel := context.WithCancel(context.Background())
	c.evidenceCancel = cancel
	c.evidenceWait.Add(1)
	go func() {
		defer c.evidenceWait.Done()
		policyTicker := time.NewTicker(90 * time.Second)
		defer policyTicker.Stop()
		reportTicker := time.NewTicker(3 * time.Second)
		defer reportTicker.Stop()
		var collector *evidencelog.Collector
		var pending *evidenceBatch
		var lastStats evidencelog.Stats
		var ticket string
		lastSuccess := time.Time{}
		lastHeartbeat := time.Time{}
		setPolicy := func() {
			requestCtx, stop := context.WithTimeout(ctx, 5*time.Second)
			policy, err := c.apiClient.GetConnectionEvidencePolicy(requestCtx)
			stop()
			if err != nil {
				// Do not start collecting without a current opt-in. Existing
				// collection pauses after a bounded policy outage.
				if collector != nil && time.Since(lastSuccess) > 5*time.Minute {
					c.server.SetEvidenceObserver(c.tag, nil)
					collector.Pause(time.Now())
				}
				if time.Since(lastSuccess) > 5*time.Minute {
					c.probeFingerprintEnabled.Store(false)
				}
				return
			}
			lastSuccess = time.Now()
			c.applyProbePolicy(policy)
			if !policy.Enabled {
				c.server.SetEvidenceObserver(c.tag, nil)
				collector = nil
				pending = nil
				ticket = ""
				lastStats = evidencelog.Stats{}
				return
			}
			if collector == nil {
				collector, err = evidencelog.New(evidenceQueueLimit)
				if err != nil {
					log.WithField("tag", c.tag).Warn("Connection evidence collector unavailable")
					return
				}
			}
			ticket = policy.Ticket
			active := collector
			active.Resume(time.Now())
			c.server.SetEvidenceObserver(c.tag, func(user, source string, sourcePort uint16, target, sniffed, network string, targetPort uint16, at time.Time) {
				uid := c.server.ResolveProbeUser(user)
				if uid <= 0 {
					active.Unresolved()
					return
				}
				active.Observe(uid, source, sourcePort, target, sniffed, network, targetPort, at)
			})
		}
		// Randomise the first poll per process without delaying node startup.
		initial := time.NewTimer(time.Duration(2+time.Now().UnixNano()%13) * time.Second)
		defer initial.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-initial.C:
				setPolicy()
			case <-policyTicker.C:
				setPolicy()
			case <-reportTicker.C:
				if collector == nil {
					continue
				}
				for attempts := 0; attempts < 8; attempts++ {
					if pending == nil {
						records := collector.Take(evidenceBatchLimit)
						stats := collector.Stats()
						if len(records) == 0 && stats == lastStats && time.Since(lastHeartbeat) < 60*time.Second {
							break
						}
						var err error
						pending, err = makeEvidenceBatch(collector, records)
						if err != nil {
							break
						}
					}
					requestCtx, stop := context.WithTimeout(ctx, 5*time.Second)
					err := c.apiClient.ReportConnectionEvidence(requestCtx, pending.id, ticket, pending.body)
					stop()
					if err != nil {
						break
					}
					if err = collector.Acknowledge(pending.records); err != nil {
						log.WithField("tag", c.tag).Warn("Connection evidence acknowledgement mismatch")
						break
					}
					lastStats = pending.stats
					lastHeartbeat = time.Now()
					pending = nil
				}
			}
		}
	}()
}
