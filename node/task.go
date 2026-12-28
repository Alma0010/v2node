package node

import (
	"context"
	"errors"
	"time"

	log "github.com/sirupsen/logrus"
	panel "github.com/wyx2685/v2node/api/v2board"
	"github.com/wyx2685/v2node/common/task"
	vCore "github.com/wyx2685/v2node/core"
)

func (c *Controller) startTasks(node *panel.NodeInfo) {
	// fetch node info task
	c.nodeInfoMonitorPeriodic = &task.Task{
		Name:     "nodeInfoMonitor",
		Interval: node.PullInterval,
		Execute:  c.nodeInfoMonitor,
		ReloadCh: c.server.ReloadCh,
	}
	// fetch user list task
	c.userReportPeriodic = &task.Task{
		Name:     "reportUserTrafficTask",
		Interval: node.PushInterval,
		Execute:  c.reportUserTrafficTask,
		ReloadCh: c.server.ReloadCh,
	}
	log.WithField("tag", c.tag).Info("Start monitor node status")
	// delay to start nodeInfoMonitor
	_ = c.nodeInfoMonitorPeriodic.Start(false)
	log.WithField("tag", c.tag).Info("Start report node status")
	_ = c.userReportPeriodic.Start(false)
	if node.Security == panel.Tls {
		switch c.info.Common.CertInfo.CertMode {
		case "none", "", "file", "self", "remote":
		default:
			c.renewCertPeriodic = &task.Task{
				Name:     "renewCertTask",
				Interval: time.Hour * 24,
				Execute:  c.renewCertTask,
				ReloadCh: c.server.ReloadCh,
			}
			log.WithField("tag", c.tag).Info("Start renew cert")
			// delay to start renewCert
			_ = c.renewCertPeriodic.Start(true)
		}
	}
}

func (c *Controller) nodeInfoMonitor(ctx context.Context) (err error) {
	c.syncMu.Lock()
	defer c.syncMu.Unlock()
	if c.closed {
		return nil
	}
	// get node info
	newN, err := c.apiClient.GetNodeInfo(ctx)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		log.WithFields(log.Fields{
			"tag": c.tag,
			"err": err,
		}).Error("Get node info failed")
		return nil
	}
	if newN != nil {
		log.WithFields(log.Fields{
			"tag": c.tag,
		}).Error("Got new node info, reload")
		if c.server.ReloadCh != nil {
			select {
			case c.server.ReloadCh <- struct{}{}:
			default:
			}
		} else {
			log.Panic("Reload failed")
		}
	}
	log.WithField("tag", c.tag).Debug("Node info no change")

	// get user info
	update, err := c.apiClient.GetUserList(ctx)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		log.WithFields(log.Fields{
			"tag": c.tag,
			"err": err,
		}).Error("Get user list failed")
		return nil
	}
	newA, err := c.apiClient.GetUserAlive(ctx)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	c.applyAlive(newA, err, time.Now())
	// node no changed, check users
	if update == nil {
		log.WithField("tag", c.tag).Debug("User list no change")
		return nil
	}
	newU := update.Users
	deleted, added, modified := compareUserList(c.userList, newU)
	if len(deleted) > 0 {
		count, err := c.server.DelUsers(deleted, c.tag, c.info)
		if count > 0 {
			c.limiter.UpdateUser(c.tag, nil, deleted[:count], nil)
			c.userList = withoutUsers(c.userList, deleted[:count])
		}
		if err != nil {
			log.WithFields(log.Fields{
				"tag": c.tag,
				"err": err,
			}).Error("Delete users failed")
			return nil
		}
	}
	if len(added) > 0 {
		// have added users
		count, err := c.server.AddUsers(&vCore.AddUsersParams{
			Tag:      c.tag,
			NodeInfo: c.info,
			Users:    added,
		})
		if count > 0 {
			c.limiter.UpdateUser(c.tag, added[:count], nil, nil)
			c.userList = append(c.userList, added[:count]...)
		}
		if err != nil {
			log.WithFields(log.Fields{
				"tag": c.tag,
				"err": err,
			}).Error("Add users failed")
			return nil
		}
	}
	if len(modified) > 0 {
		c.limiter.UpdateUser(c.tag, nil, nil, modified)
	}
	c.userList = newU
	c.apiClient.CommitUserList(update)
	log.WithField("tag", c.tag).Infof("%d user deleted, %d user added, %d user modified", len(deleted), len(added), len(modified))
	return nil
}

func (c *Controller) applyAlive(counts map[int]int, err error, now time.Time) {
	if err == nil && counts != nil {
		c.lastAlive = now
		c.limiter.SetAliveList(counts)
		return
	}
	log.WithField("tag", c.tag).Warn("Device count refresh failed")
	// Stale global counts must not lock users out indefinitely.
	if !c.lastAlive.IsZero() && now.Sub(c.lastAlive) >= 3*c.info.PullInterval {
		c.limiter.SetAliveList(nil)
		c.lastAlive = time.Time{}
	}
}
