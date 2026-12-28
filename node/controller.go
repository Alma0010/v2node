package node

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	log "github.com/sirupsen/logrus"
	panel "github.com/wyx2685/v2node/api/v2board"
	"github.com/wyx2685/v2node/common/probeaudit"
	"github.com/wyx2685/v2node/common/task"
	"github.com/wyx2685/v2node/common/trafficjournal"
	"github.com/wyx2685/v2node/conf"
	"github.com/wyx2685/v2node/core"
	"github.com/wyx2685/v2node/limiter"
)

type Controller struct {
	server                  *core.V2Core
	apiClient               *panel.Client
	tag                     string
	limiter                 *limiter.Limiter
	userList                []panel.UserInfo
	lastAlive               time.Time
	reported                map[int]time.Time
	conf                    *conf.NodeConfig
	info                    *panel.NodeInfo
	nodeInfoMonitorPeriodic *task.Task
	userReportPeriodic      *task.Task
	renewCertPeriodic       *task.Task
	trafficMu               sync.Mutex
	trafficJournal          *trafficjournal.Journal
	trafficStopped          bool
	probeCollector          *probeaudit.Collector
	probeCancel             context.CancelFunc
	probeReleaseHello       func()
	probeWait               sync.WaitGroup
	probeUnresolved         atomic.Uint64
	probeFingerprintEnabled atomic.Bool
	probePolicy             atomic.Pointer[probeaudit.Policy]
	evidenceCancel          context.CancelFunc
	evidenceWait            sync.WaitGroup
	syncMu                  sync.Mutex
	closed                  bool
}

// NewController return a Node controller with default parameters.
func NewController(api *panel.Client, conf *conf.NodeConfig, info *panel.NodeInfo) *Controller {
	controller := &Controller{
		apiClient: api,
		info:      info,
		conf:      conf,
	}
	return controller
}

// Start implement the Start() function of the service interface
func (c *Controller) Start(x *core.V2Core) (startErr error) {
	// Init Core
	c.server = x
	var err error
	// First fetch Node Info
	node := c.info
	if node == nil {
		c.info, err = c.apiClient.GetNodeInfo(context.Background())
		if err != nil {
			return fmt.Errorf("get node info error: %s", err)
		}
		node = c.info
	}
	// Update user
	userUpdate, err := c.apiClient.GetUserList(context.Background())
	if err != nil {
		return fmt.Errorf("get user list error: %s", err)
	}
	if userUpdate == nil {
		return fmt.Errorf("get user list error: no initial user snapshot")
	}
	c.userList = userUpdate.Users
	alive, err := c.apiClient.GetUserAlive(context.Background())
	if err != nil {
		log.WithField("tag", node.Tag).Warn("Starting without device counts, retrying on next poll")
	} else {
		c.lastAlive = time.Now()
	}
	c.tag = node.Tag
	cacheDir := c.conf.TrafficCacheDir
	if cacheDir == "" {
		cacheDir, err = os.UserCacheDir()
		if err != nil {
			return fmt.Errorf("traffic cache directory: %w", err)
		}
		cacheDir = filepath.Join(cacheDir, "v2node", "traffic")
	}
	c.trafficJournal, err = trafficjournal.Open(cacheDir, c.conf.APIHost, c.conf.NodeID)
	if err != nil {
		return fmt.Errorf("open traffic journal: %w", err)
	}
	defer func() {
		if startErr != nil {
			_ = c.trafficJournal.Close()
			c.trafficJournal = nil
		}
	}()
	if count, err := c.trafficJournal.Unconfirmed(); err == nil && count > 0 {
		log.WithField("tag", c.tag).Warnf("%d legacy traffic batches need reconciliation in %s", count, c.trafficJournal.Dir())
	}

	// add limiter
	minimum := 0
	if cfg := c.info.Common.BaseConfig; cfg != nil {
		minimum = cfg.DeviceOnlineMinTraffic
	}
	l := limiter.AddLimiter(c.info.Type, c.tag, c.userList, alive, minimum)
	c.limiter = l
	if node.Security == panel.Tls {
		err = c.requestCert()
		if err != nil {
			return fmt.Errorf("request cert error: %s", err)
		}
	}
	// Add new tag
	err = c.server.AddNode(c.tag, node)
	if err != nil {
		return fmt.Errorf("add new node error: %s", err)
	}
	added, err := c.server.AddUsers(&core.AddUsersParams{
		Tag:      c.tag,
		Users:    c.userList,
		NodeInfo: node,
	})
	if err != nil {
		return fmt.Errorf("add users error: %s", err)
	}
	c.apiClient.CommitUserList(userUpdate)
	log.WithField("tag", c.tag).Infof("Added %d new users", added)
	c.info = node
	if node.Common.BaseConfig != nil && node.Common.BaseConfig.ProbeObservationEnabled {
		if err := c.startProbeObservation(); err != nil {
			log.WithFields(log.Fields{"tag": c.tag, "err": err}).Warn("Probe observation unavailable")
		}
	}
	c.startTasks(node)
	c.startConnectionEvidenceControl()
	return nil
}

// Close implement the Close() function of the service interface
func (c *Controller) Close() error {
	if c.evidenceCancel != nil {
		c.server.SetEvidenceObserver(c.tag, nil)
		c.evidenceCancel()
		c.evidenceWait.Wait()
		// A policy response may race with shutdown. Remove the observer again
		// after the worker exits so a reused tag cannot retain an old collector.
		c.server.SetEvidenceObserver(c.tag, nil)
		c.apiClient.CloseConnectionEvidence()
	}
	if c.probeCancel != nil {
		c.probeCancel()
		c.probeWait.Wait()
		c.server.SetProbeObserver(c.tag, nil)
		c.server.SetProbePolicy(c.tag, nil)
		if c.probeReleaseHello != nil {
			c.probeReleaseHello()
		}
	}
	if c.nodeInfoMonitorPeriodic != nil {
		c.nodeInfoMonitorPeriodic.Close()
	}
	if c.userReportPeriodic != nil {
		c.userReportPeriodic.Close()
	}
	if c.renewCertPeriodic != nil {
		c.renewCertPeriodic.Close()
	}
	c.syncMu.Lock()
	defer c.syncMu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	c.trafficMu.Lock()
	defer c.trafficMu.Unlock()
	c.trafficStopped = true
	if len(c.userList) > 0 {
		if _, err := c.server.DelUsers(c.userList, c.tag, c.info); err != nil {
			log.WithFields(log.Fields{"tag": c.tag, "err": err}).Warn("Close node users failed")
		}
	}
	nodeErr := c.server.DelNode(c.tag)
	var saveErr error
	if c.trafficJournal != nil {
		_, saveErr = c.collectTraffic(0)
		if err := c.trafficJournal.Close(); err != nil && saveErr == nil {
			saveErr = err
		}
	}
	limiter.DeleteLimiter(c.tag)
	if nodeErr != nil {
		return fmt.Errorf("del node error: %s", nodeErr)
	}
	if saveErr != nil {
		return fmt.Errorf("save node traffic during shutdown: %w", saveErr)
	}
	return nil
}
