package limiter

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	panel "github.com/wyx2685/v2node/api/v2board"
	"github.com/wyx2685/v2node/common/format"
	"github.com/wyx2685/v2node/common/rate"
)

var limitLock sync.RWMutex
var limiter map[string]*Limiter

func Init() {
	limiter = map[string]*Limiter{}
}

// Most accounts use one address per interval. Allocate a secondary map
// only when the same account connects from additional addresses.
type onlineSources struct {
	first string
	uid   int
	more  map[string]int
}

type onlineWindow map[string]onlineSources

func (w onlineWindow) has(tag, ip string, uid int) bool {
	s, ok := w[tag]
	if !ok {
		return false
	}
	if s.first == ip {
		return s.uid == uid
	}
	id, ok := s.more[ip]
	return ok && id == uid
}

func (w *onlineWindow) put(tag, ip string, uid int) {
	if *w == nil {
		*w = make(onlineWindow)
	}
	s, ok := (*w)[tag]
	if !ok || s.first == ip {
		s.first, s.uid = ip, uid
		(*w)[tag] = s
		return
	}
	if s.more == nil {
		s.more = make(map[string]int)
		(*w)[tag] = s
	}
	s.more[ip] = uid
}

// Rotate under the shard lock. Drop oversized windows after a traffic spike.
func (w onlineWindow) reset() onlineWindow {
	if len(w) > 512 {
		return nil
	}
	clear(w)
	return w
}

type onlineShard struct {
	sync.Mutex
	current, previous onlineWindow
	open              map[leaseKey]*Lease
	active            map[*DeviceTraffic]struct{}
}

type Limiter struct {
	Nodetype      string // Node type, e.g. "v2ray", "trojan", "shadowsocks"
	SpeedLimit    int    // Node speed limit in Mbps
	online        [32]onlineShard
	minimum       int64
	UUIDtoUID     map[string]int // Key: UUID, value: Uid
	UserLimitInfo *sync.Map      // Key: TagUUID value: UserLimitInfo
	SpeedLimiter  *sync.Map      // key: TagUUID, value: *DynamicBucket
	aliveMu       sync.RWMutex
	aliveList     map[int]int // Key: Uid, value: alive_ip
}

type UserLimitInfo struct {
	generation        *byte
	UID               int
	SpeedLimit        int
	DeviceLimit       int
	DynamicSpeedLimit int
	ExpireTime        int64
	OverLimit         bool
}

func AddLimiter(nodetype string, tag string, users []panel.UserInfo, aliveList map[int]int, onlineMinKB ...int) *Limiter {
	l := &Limiter{
		Nodetype:      nodetype,
		UserLimitInfo: new(sync.Map),
		SpeedLimiter:  new(sync.Map),
		aliveList:     aliveList,
	}
	if len(onlineMinKB) > 0 && onlineMinKB[0] > 0 {
		l.minimum = int64(onlineMinKB[0]) * 1000
	}
	uuidmap := make(map[string]int, len(users))
	for i := range users {
		uuidmap[users[i].Uuid] = users[i].Id
		userLimit := &UserLimitInfo{generation: new(byte)}
		userLimit.UID = users[i].Id
		if users[i].SpeedLimit != 0 {
			userLimit.SpeedLimit = users[i].SpeedLimit
		}
		if users[i].DeviceLimit != 0 {
			userLimit.DeviceLimit = users[i].DeviceLimit
		}
		userLimit.OverLimit = false
		l.UserLimitInfo.Store(format.UserTag(tag, users[i].Uuid), userLimit)
	}
	l.UUIDtoUID = uuidmap
	limitLock.Lock()
	limiter[tag] = l
	limitLock.Unlock()
	return l
}

func GetLimiter(tag string) (info *Limiter, err error) {
	limitLock.RLock()
	info, ok := limiter[tag]
	limitLock.RUnlock()
	if !ok {
		return nil, errors.New("not found")
	}
	return info, nil
}

func DeleteLimiter(tag string) {
	limitLock.Lock()
	delete(limiter, tag)
	limitLock.Unlock()
}

func (l *Limiter) UpdateUser(tag string, added []panel.UserInfo, deleted []panel.UserInfo, modified []panel.UserInfo) {
	for i := range deleted {
		key := format.UserTag(tag, deleted[i].Uuid)
		l.UserLimitInfo.Delete(key)
		sh := &l.online[uint(deleted[i].Id)%uint(len(l.online))]
		sh.Lock()
		delete(sh.current, key)
		delete(sh.previous, key)
		sh.Unlock()
		l.SpeedLimiter.Delete(key)
		delete(l.UUIDtoUID, deleted[i].Uuid)
		l.aliveMu.Lock()
		delete(l.aliveList, deleted[i].Id)
		l.aliveMu.Unlock()
	}
	for i := range modified {
		key := format.UserTag(tag, modified[i].Uuid)
		if v, ok := l.UserLimitInfo.Load(key); ok {
			u := *v.(*UserLimitInfo)
			u.SpeedLimit = modified[i].SpeedLimit
			u.DeviceLimit = modified[i].DeviceLimit
			l.UserLimitInfo.CompareAndSwap(key, v, &u)
		}
		limit := int64(determineSpeedLimit(l.SpeedLimit, modified[i].SpeedLimit)) * 1000000 / 8
		if limit > 0 {
			if v, ok := l.SpeedLimiter.Load(key); ok {
				d := v.(*rate.DynamicBucket)
				d.Update(limit)
			} else {
				d := rate.NewDynamicBucket(limit)
				l.SpeedLimiter.Store(key, d)
			}
		} else {
			l.SpeedLimiter.Delete(key)
		}
	}
	for i := range added {
		userLimit := &UserLimitInfo{generation: new(byte),
			UID: added[i].Id,
		}
		if added[i].SpeedLimit != 0 {
			userLimit.SpeedLimit = added[i].SpeedLimit
			userLimit.ExpireTime = 0
		}
		if added[i].DeviceLimit != 0 {
			userLimit.DeviceLimit = added[i].DeviceLimit
		}
		userLimit.OverLimit = false
		l.UserLimitInfo.Store(format.UserTag(tag, added[i].Uuid), userLimit)
		l.UUIDtoUID[added[i].Uuid] = added[i].Id
	}
}

func (l *Limiter) SetAliveList(alive map[int]int) {
	l.aliveMu.Lock()
	l.aliveList = alive
	l.aliveMu.Unlock()
}

func (l *Limiter) UpdateDynamicSpeedLimit(tag, uuid string, limit int, expire time.Time) error {
	if v, ok := l.UserLimitInfo.Load(format.UserTag(tag, uuid)); ok {
		info := *v.(*UserLimitInfo)
		info.DynamicSpeedLimit = limit
		info.ExpireTime = expire.Unix()
		if !l.UserLimitInfo.CompareAndSwap(format.UserTag(tag, uuid), v, &info) {
			return errors.New("user changed")
		}
	} else {
		return errors.New("not found")
	}
	return nil
}

func (l *Limiter) CheckLimit(taguuid string, ip string, noUDPsource bool) (DynamicBucket *rate.DynamicBucket, Reject bool) {
	w, rejected, _ := l.CheckDevice(taguuid, ip, noUDPsource)
	return w, rejected
}

// A Lease is shared by concurrent streams from the same account and IP.
// Each successful OpenDevice call owns one release, including on dispatch errors.
type leaseKey struct {
	tag, ip    string
	uid        int
	generation *byte
}
type Lease struct {
	leaseKey
	sh   *onlineShard
	refs int
}

func (s *Lease) Release() {
	if s == nil {
		return
	}
	s.sh.Lock()
	s.refs--
	if s.refs == 0 {
		delete(s.sh.open, s.leaseKey)
	}
	s.sh.Unlock()
}

func (l *Limiter) OpenDevice(tag, ip string, tcp bool) (*rate.DynamicBucket, bool, *DeviceTraffic, *Lease) {
	var lease *Lease
	w, reject, m := l.checkDevice(tag, ip, tcp, &lease)
	return w, reject, m, lease
}

// CheckDevice also returns a traffic meter when the node filters online IPs.
func (l *Limiter) CheckDevice(taguuid, ip string, noUDPsource bool) (bucket *rate.DynamicBucket, rejected bool, meter *DeviceTraffic) {
	return l.checkDevice(taguuid, ip, noUDPsource, nil)
}
func (l *Limiter) checkDevice(taguuid, ip string, noUDPsource bool, lease **Lease) (bucket *rate.DynamicBucket, rejected bool, meter *DeviceTraffic) {
	// check if ipv4 mapped ipv6
	ip = strings.TrimPrefix(ip, "::ffff:")

	// check and gen speed limit Bucket
	nodeLimit := l.SpeedLimit
	userLimit := 0
	deviceLimit := 0
	var uid int
	var generation *byte
	if v, ok := l.UserLimitInfo.Load(taguuid); ok {
		u := v.(*UserLimitInfo)
		deviceLimit = u.DeviceLimit
		uid = u.UID
		if u.ExpireTime != 0 && u.ExpireTime <= time.Now().Unix() {
			userLimit = u.SpeedLimit
		} else {
			userLimit = determineSpeedLimit(u.SpeedLimit, u.DynamicSpeedLimit)
		}
		generation = u.generation

	} else {
		return nil, true, nil
	}
	if noUDPsource || l.Nodetype == "hysteria2" || l.Nodetype == "tuic" {
		if !l.admit(taguuid, uid, ip, deviceLimit, generation, lease) {
			return nil, true, nil
		}
		if l.minimum > 0 {
			meter = &DeviceTraffic{sh: &l.online[uint(uid)%uint(len(l.online))], tag: taguuid, ip: ip, uid: uid, generation: generation}
			meter.bytes.Store(-1)
		}
	}
	limit := int64(determineSpeedLimit(nodeLimit, userLimit)) * 1000000 / 8 // If you need the Speed limit
	if limit > 0 {
		if v, ok := l.SpeedLimiter.Load(taguuid); ok {
			return v.(*rate.DynamicBucket), false, meter
		} else {
			d := rate.NewDynamicBucket(limit)
			actual, _ := l.SpeedLimiter.LoadOrStore(taguuid, d)
			return actual.(*rate.DynamicBucket), false, meter
		}
	} else {
		return nil, false, meter
	}
}

func (l *Limiter) admit(tag string, uid int, ip string, limit int, generation *byte, lease **Lease) bool {
	sh := &l.online[uint(uid)%uint(len(l.online))]
	sh.Lock()
	defer sh.Unlock()
	if v, ok := l.UserLimitInfo.Load(tag); !ok || v.(*UserLimitInfo).generation != generation {
		return false
	}
	if !sh.current.has(tag, ip, uid) {
		if limit > 0 && !sh.previous.has(tag, ip, uid) {
			l.aliveMu.RLock()
			count := l.aliveList[uid]
			l.aliveMu.RUnlock()
			if count >= limit {
				return false
			}
		}
		sh.current.put(tag, ip, uid)
	}
	if lease != nil && l.minimum == 0 {
		if sh.open == nil {
			sh.open = make(map[leaseKey]*Lease)
		}
		key := leaseKey{tag, ip, uid, generation}
		s := sh.open[key]
		if s == nil {
			s = &Lease{leaseKey: key, sh: sh}
			sh.open[key] = s
		}
		s.refs++
		*lease = s
	}
	return true
}

// A connection joins the current interval on its first byte. Idle connections
// retain their own meter without keeping a reference in the limiter.
type DeviceTraffic struct {
	bytes      atomic.Int64
	sh         *onlineShard
	tag, ip    string
	uid        int
	generation *byte
}

func (m *DeviceTraffic) Add(n int64) {
	if n <= 0 {
		return
	}
	for {
		old := m.bytes.Load()
		if old >= 0 {
			if m.bytes.CompareAndSwap(old, old+n) {
				return
			}
			continue
		}
		m.sh.Lock()
		if m.bytes.Load() < 0 {
			if m.sh.active == nil {
				m.sh.active = make(map[*DeviceTraffic]struct{})
			}
			m.sh.active[m] = struct{}{}
			m.bytes.Store(n)
			m.sh.Unlock()
			return
		}
		m.sh.Unlock()
	}
}

func (l *Limiter) GetOnlineDevice() (*[]panel.OnlineUser, error) {
	var users []panel.OnlineUser
	for i := range l.online {
		sh := &l.online[i]
		sh.Lock()
		// Rotate both generations under one lock so reconnects see a complete snapshot.
		sh.previous, sh.current = sh.current, sh.previous.reset()
		if l.minimum > 0 {
			type source struct {
				uid int
				ip  string
			}
			totals := make(map[source]int64, min(len(sh.active), len(sh.previous)))
			for m := range sh.active {
				n := m.bytes.Swap(-1)
				if v, ok := l.UserLimitInfo.Load(m.tag); !ok || v.(*UserLimitInfo).generation != m.generation {
					continue
				}
				totals[source{m.uid, m.ip}] += n
				sh.previous.put(m.tag, m.ip, m.uid)
			}
			if len(sh.active) > 512 {
				sh.active = nil
			} else {
				clear(sh.active)
			}
			sh.Unlock()
			for k, n := range totals {
				if n >= l.minimum {
					users = append(users, panel.OnlineUser{UID: k.uid, IP: k.ip})
				}
			}
			continue
		}
		for s := range sh.open {
			if v, ok := l.UserLimitInfo.Load(s.tag); !ok || v.(*UserLimitInfo).generation != s.generation {
				continue
			}
			sh.previous.put(s.tag, s.ip, s.uid)
		}
		for _, ips := range sh.previous {
			users = append(users, panel.OnlineUser{UID: ips.uid, IP: ips.first})
			for ip, uid := range ips.more {
				users = append(users, panel.OnlineUser{UID: uid, IP: ip})
			}
		}
		sh.Unlock()
	}
	return &users, nil
}

type UserIpList struct {
	Uid    int      `json:"Uid"`
	IpList []string `json:"Ips"`
}
