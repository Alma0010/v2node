package node

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	log "github.com/sirupsen/logrus"
	panel "github.com/wyx2685/v2node/api/v2board"
	"github.com/wyx2685/v2node/common/probeaudit"
	xtls "github.com/xtls/xray-core/transport/internet/tls"
)

const probeQueueLimit = 8192
const probeBatchLimit = 128
const probeBatchByteLimit = 120 * 1024

func (c *Controller) startProbeObservation() error {
	collector, err := probeaudit.New(probeQueueLimit)
	if err != nil {
		return err
	}
	c.probeCollector = collector
	if c.info.Common.ServerPort > 0 && c.info.Common.ServerPort <= 65535 {
		c.probeReleaseHello = xtls.AcquireProbeHelloPort(uint16(c.info.Common.ServerPort))
	}
	c.server.SetProbePolicy(c.tag, func() *probeaudit.Policy {
		if !c.probeFingerprintEnabled.Load() {
			return nil
		}
		return c.probePolicy.Load()
	})
	c.server.SetProbeObserver(c.tag, func(user, source, requested, sniffed, network string, port uint16, at time.Time, meta probeaudit.Metadata) {
		selected := probeaudit.Selected(requested, sniffed, port)
		if meta.Policy != nil {
			host, _ := meta.Policy.Target(requested, sniffed, port)
			selected = host != ""
		}
		if !c.probeFingerprintEnabled.Load() {
			meta.AnyTLS0011, meta.OuterJA4Match, meta.InnerJA4Match = false, false, false
		}
		if !selected && ((meta.ClientName != "absent" && !meta.TripleMatch() && len(meta.MatchedRules) == 0) || meta.TLSConnectionID == "" || meta.TLSHelloHash == "") {
			return
		}
		uid := c.server.ResolveProbeUser(user)
		if uid <= 0 {
			c.probeUnresolved.Add(1)
			return
		}
		if selected {
			collector.ObserveWithMetadata(uid, source, requested, sniffed, network, port, at, meta)
		} else {
			collector.ObserveFingerprint(uid, source, at, meta)
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	c.probeCancel = cancel
	c.probeWait.Add(1)
	go func() {
		defer c.probeWait.Done()
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		var lastDropped, lastUnresolved uint64
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				collector.PruneFingerprints(time.Now().Add(-10 * time.Minute))
				if dropped := collector.Dropped(); dropped > lastDropped {
					log.WithFields(log.Fields{"tag": c.tag, "total": dropped}).Warn("Probe observation dropped: queue full, fingerprint limit, or collector busy")
					lastDropped = dropped
				}
				if unresolved := c.probeUnresolved.Load(); unresolved > lastUnresolved {
					log.WithFields(log.Fields{"tag": c.tag, "total": unresolved}).Warn("Probe observation skipped during user refresh or missing identity")
					lastUnresolved = unresolved
				}
				if err := c.reportProbeObservations(ctx); err != nil && ctx.Err() == nil {
					log.WithFields(log.Fields{"tag": c.tag, "err": err}).Warn("Probe observation report failed")
				}
			}
		}
	}()
	return nil
}

func (c *Controller) reportProbeObservations(ctx context.Context) error {
	for i := 0; i < 8; i++ {
		samples := c.probeCollector.Snapshot(probeBatchLimit)
		if len(samples) == 0 {
			return nil
		}
		observations := make([]panel.ProbeObservation, 0, len(samples))
		h := sha256.New()
		consumed, encodedBytes := 0, len(`{"observations":[]}`)
		for index, sample := range samples {
			if sample.Metadata.Policy != nil && c.probePolicy.Load() == nil {
				// A downgraded or disabled panel cannot accept new target data.
				consumed = index + 1
				continue
			}
			if !c.probeFingerprintEnabled.Load() && (sample.Metadata.AnyTLS0011 || sample.Metadata.OuterJA4Match || sample.Metadata.InnerJA4Match) {
				consumed = index + 1
				continue
			}
			observation := panel.ProbeObservation{
				ID: sample.ID, UID: sample.UID, SourceIP: sample.SourceIP, Target: sample.Target,
				TargetSource: sample.TargetSource, Network: sample.Network, Port: sample.Port,
				RequestedByIP: sample.RequestedByIP, DestinationIP: sample.DestinationIP,
				ObservedAtMS:    sample.ObservedAtMS,
				TLSConnectionID: sample.Metadata.TLSConnectionID, TLSHelloHash: sample.Metadata.TLSHelloHash,
				TLSHelloLimited: sample.Metadata.TLSHelloLimited, ClientName: sample.Metadata.ClientName,
				AnyTLS0011: sample.Metadata.AnyTLS0011, OuterJA4Match: sample.Metadata.OuterJA4Match,
				InnerJA4Match: sample.Metadata.InnerJA4Match,
			}
			if sample.Metadata.Policy != nil {
				revision := sample.Metadata.Policy.Revision
				observation.PolicyRevision = &revision
				observation.ClientDigest = sample.Metadata.ClientDigest
				observation.OuterJA4 = sample.Metadata.OuterJA4
				observation.InnerJA4 = sample.Metadata.InnerJA4
				observation.MatchedRules = sample.Metadata.MatchedRules
			}
			encoded, err := json.Marshal(observation)
			if err != nil {
				return err
			}
			if encodedBytes+len(encoded)+1 > probeBatchByteLimit && len(observations) > 0 {
				break
			}
			encodedBytes += len(encoded) + 1
			consumed = index + 1
			_, _ = h.Write([]byte(sample.ID + "\n"))
			observations = append(observations, observation)
		}
		if len(observations) > 0 {
			batch := hex.EncodeToString(h.Sum(nil))
			if err := c.apiClient.ReportProbeObservations(ctx, batch, observations); err != nil {
				return err
			}
		}
		if err := c.probeCollector.Acknowledge(samples[:consumed]); err != nil {
			return err
		}
	}
	return nil
}
