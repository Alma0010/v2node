package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	log "github.com/sirupsen/logrus"
	panel "github.com/wyx2685/v2node/api/v2board"
	"github.com/wyx2685/v2node/common/trafficjournal"
)

func (c *Controller) reportUserTrafficTask(ctx context.Context) (err error) {
	c.trafficMu.Lock()
	defer c.trafficMu.Unlock()
	if c.trafficStopped {
		return nil
	}
	var reportmin = 0

	if c.info.Common.BaseConfig != nil {
		reportmin = c.info.Common.BaseConfig.NodeReportMinTraffic
	}
	_, err = c.collectTraffic(reportmin)
	if err != nil {
		log.WithFields(log.Fields{"tag": c.tag, "err": err}).Error("Save user traffic failed")
	}
	if err := c.sendTraffic(ctx); err != nil {
		log.WithFields(log.Fields{"tag": c.tag, "err": err}).Warn("Report user traffic failed")
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
	}

	if onlineDevice, err := c.limiter.GetOnlineDevice(); err != nil {
		log.WithFields(log.Fields{
			"tag": c.tag,
			"err": err,
		}).Info("Get online device failed")
	} else if err := c.reportOnline(ctx, *onlineDevice, time.Now()); err != nil {
		log.WithFields(log.Fields{"tag": c.tag, "err": err}).Warn("Report online users failed")
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}

	return nil
}

func (c *Controller) collectTraffic(minTraffic int) ([]panel.UserTraffic, error) {
	if c.trafficJournal == nil {
		return nil, errors.New("traffic journal is not open")
	}
	return c.server.CollectUserTraffic(c.tag, minTraffic, func(traffic []panel.UserTraffic) error {
		if len(traffic) > 50000 {
			return errors.New("traffic snapshot exceeds 50000 users")
		}
		data := make(map[int][2]int64, len(traffic))
		for _, row := range traffic {
			data[row.UID] = [2]int64{row.Upload, row.Download}
		}
		body, err := json.Marshal(data)
		if err != nil {
			return err
		}
		_, err = c.trafficJournal.Store(body)
		if errors.Is(err, trafficjournal.ErrVisible) {
			log.WithFields(log.Fields{"tag": c.tag, "err": err}).Error("Traffic journal directory sync failed")
			return nil
		}
		return err
	})
}

func (c *Controller) sendTraffic(ctx context.Context) error {
	first, err := c.trafficJournal.Next()
	if err != nil || first == nil {
		return err
	}
	reliable, err := c.apiClient.TrafficBatchSupported(ctx)
	if err != nil {
		return err
	}
	for i := 0; i < 32; i++ {
		batch := first
		if i > 0 {
			batch, err = c.trafficJournal.Next()
			if err != nil || batch == nil {
				return err
			}
		}
		if batch.Reliable && !reliable {
			return errors.New("panel no longer supports a previously attempted reliable traffic batch")
		}
		if reliable {
			if err := c.trafficJournal.StageReliable(batch); err != nil {
				return err
			}
			if err := c.apiClient.ReportTrafficBatch(ctx, batch.ID, batch.Body); err != nil {
				return err
			}
		} else {
			if err := c.trafficJournal.StageLegacy(batch); err != nil {
				return err
			}
			if err := c.apiClient.ReportLegacyTraffic(ctx, batch.Body); err != nil {
				return fmt.Errorf("legacy batch %s requires reconciliation in %s: %w", batch.ID, c.trafficJournal.Dir(), err)
			}
		}
		if err := c.trafficJournal.Remove(batch); err != nil {
			return err
		}
	}
	return nil
}

func compareUserList(old, new []panel.UserInfo) (deleted, added, modified []panel.UserInfo) {
	oldMap := make(map[string]panel.UserInfo, len(old))
	for _, u := range old {
		oldMap[u.Uuid] = u
	}

	for _, u := range new {
		if o, ok := oldMap[u.Uuid]; !ok {
			added = append(added, u)
		} else {
			if o.Id != u.Id {
				deleted = append(deleted, o)
				added = append(added, u)
			} else if o.SpeedLimit != u.SpeedLimit || o.DeviceLimit != u.DeviceLimit {
				modified = append(modified, u)
			}
			delete(oldMap, u.Uuid)
		}
	}

	for _, o := range oldMap {
		deleted = append(deleted, o)
	}

	return deleted, added, modified
}

func withoutUsers(users, removed []panel.UserInfo) []panel.UserInfo {
	removedUUIDs := make(map[string]struct{}, len(removed))
	for _, user := range removed {
		removedUUIDs[user.Uuid] = struct{}{}
	}
	remaining := make([]panel.UserInfo, 0, len(users))
	for _, user := range users {
		if _, removed := removedUUIDs[user.Uuid]; !removed {
			remaining = append(remaining, user)
		}
	}
	return remaining
}

// Called under trafficMu. Keep only IDs, never replay stale addresses.
// A lost response may mean the panel already stored the snapshot.
func (c *Controller) reportOnline(ctx context.Context, users []panel.OnlineUser, now time.Time) error {
	if len(users) == 0 && len(c.reported) == 0 {
		return nil
	}
	if c.reported == nil {
		c.reported = make(map[int]time.Time)
	}
	data := make(map[int][]string, len(c.reported))
	for _, u := range users {
		data[u.UID] = append(data[u.UID], u.IP)
		c.reported[u.UID] = now
	}
	for id, last := range c.reported {
		if _, ok := data[id]; ok {
			continue
		}
		// Bound retry state even during a prolonged outage.
		if now.Sub(last) > max(3*c.info.PushInterval, 2*time.Minute) {
			delete(c.reported, id)
			continue
		}
		data[id] = []string{}
	}
	if len(data) == 0 {
		return nil
	}
	if err := c.apiClient.ReportNodeOnlineUsers(ctx, &data); err != nil {
		return err
	}
	for id, ips := range data {
		if len(ips) == 0 {
			delete(c.reported, id)
		}
	}
	return nil
}
