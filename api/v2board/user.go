package panel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"encoding/json/v2"

	"github.com/vmihailenco/msgpack/v5"
)

type OnlineUser struct {
	UID int
	IP  string
}

type UserInfo struct {
	Id          int    `json:"id" msgpack:"id"`
	Uuid        string `json:"uuid" msgpack:"uuid"`
	SpeedLimit  int    `json:"speed_limit" msgpack:"speed_limit"`
	DeviceLimit int    `json:"device_limit" msgpack:"device_limit"`
}

type UserListBody struct {
	Users []UserInfo `json:"users" msgpack:"users"`
}

// A nil update means the panel returned 304. An update can contain zero users.
type UserListUpdate struct {
	Users []UserInfo
	etag  string
}

type AliveMap struct {
	Alive map[int]int `json:"alive"`
}

// GetUserList will pull user from v2board
func (c *Client) GetUserList(ctx context.Context) (*UserListUpdate, error) {
	const path = "/api/v1/server/UniProxy/user"
	r, err := c.client.R().
		SetContext(ctx).
		SetHeader("If-None-Match", c.userEtag).
		SetHeader("X-Response-Format", "msgpack").
		SetDoNotParseResponse(true).
		Get(path)
	if err != nil {
		return nil, err
	}
	if r == nil || r.RawResponse == nil {
		return nil, fmt.Errorf("received nil response or raw response")
	}
	defer r.RawResponse.Body.Close()

	if r.StatusCode() == 304 {
		if c.userEtag == "" {
			return nil, fmt.Errorf("received 304 without an applied user list")
		}
		return nil, nil
	}
	if r.StatusCode() != 200 {
		return nil, fmt.Errorf("fetch user list: panel returned HTTP %d", r.StatusCode())
	}
	// Raw streaming responses bypass Resty's response size limit.
	const maxSnapshot = 64 << 20
	if r.RawResponse.ContentLength > maxSnapshot {
		return nil, fmt.Errorf("user list exceeds 64 MiB")
	}
	body := &io.LimitedReader{R: r.RawResponse.Body, N: maxSnapshot + 1}
	userlist := &UserListBody{}
	if strings.Contains(r.Header().Get("Content-Type"), "application/x-msgpack") {
		decoder := msgpack.NewDecoder(body)
		if err := decoder.Decode(userlist); err != nil {
			return nil, fmt.Errorf("decode user list error: %w", err)
		}
		var extra any
		if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
			if err == nil {
				return nil, fmt.Errorf("decode user list error: extra MessagePack value")
			}
			return nil, fmt.Errorf("decode user list error: trailing MessagePack data: %w", err)
		}
	} else {
		if err := json.UnmarshalRead(body, userlist); err != nil {
			return nil, fmt.Errorf("decode user list error: %w", err)
		}
	}
	if body.N == 0 {
		return nil, fmt.Errorf("user list exceeds 64 MiB")
	}
	if userlist.Users == nil {
		return nil, fmt.Errorf(`decode user list error: missing or null "users" array`)
	}
	seen := make(map[string]struct{}, len(userlist.Users))
	for _, user := range userlist.Users {
		if user.Uuid == "" {
			return nil, fmt.Errorf("decode user list error: empty user UUID")
		}
		if _, exists := seen[user.Uuid]; exists {
			return nil, fmt.Errorf("decode user list error: duplicate user UUID")
		}
		seen[user.Uuid] = struct{}{}
	}
	return &UserListUpdate{Users: userlist.Users, etag: r.Header().Get("ETag")}, nil
}

// CommitUserList acknowledges a snapshot only after it has been applied.
func (c *Client) CommitUserList(update *UserListUpdate) {
	if update != nil {
		c.userEtag = update.etag
	}
}

// GetUserAlive will fetch the alive_ip count for users
func (c *Client) GetUserAlive(ctx context.Context) (map[int]int, error) {
	c.AliveMap = &AliveMap{}
	const path = "/api/v1/server/UniProxy/alivelist"
	r, err := c.client.R().
		SetContext(ctx).
		ForceContentType("application/json").
		Get(path)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		c.AliveMap.Alive = make(map[int]int)
		return c.AliveMap.Alive, nil
	}
	if r == nil || r.RawResponse == nil || r.StatusCode() >= 399 {
		c.AliveMap.Alive = make(map[int]int)
		return c.AliveMap.Alive, nil
	}
	defer r.RawResponse.Body.Close()
	if err := json.Unmarshal(r.Body(), c.AliveMap); err != nil {
		fmt.Printf("unmarshal user alive list error: %s", err)
		c.AliveMap.Alive = make(map[int]int)
	}

	return c.AliveMap.Alive, nil
}

type UserTraffic struct {
	UID      int
	Upload   int64
	Download int64
}

// ReportUserTraffic reports the user traffic
func (c *Client) ReportUserTraffic(ctx context.Context, userTraffic []UserTraffic) error {
	data := make(map[int][]int64, len(userTraffic))
	for i := range userTraffic {
		data[userTraffic[i].UID] = []int64{userTraffic[i].Upload, userTraffic[i].Download}
	}
	const path = "/api/v1/server/UniProxy/push"
	_, err := c.client.R().
		SetContext(ctx).
		SetBody(data).
		ForceContentType("application/json").
		Post(path)
	if err != nil {
		return err
	}
	return nil
}

func (c *Client) ReportNodeOnlineUsers(ctx context.Context, data *map[int][]string) error {
	const path = "/api/v1/server/UniProxy/alive"
	_, err := c.client.R().
		SetContext(ctx).
		SetBody(data).
		ForceContentType("application/json").
		Post(path)

	if err != nil {
		return err
	}

	return nil
}
