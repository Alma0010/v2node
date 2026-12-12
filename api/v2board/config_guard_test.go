package panel

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestPanelConfigRecovery(t *testing.T) {
	const valid = `{"protocol":"vless","base_config":{"push_interval":"30","pull_interval":60}}`
	for _, tc := range []struct {
		code int
		body string
	}{
		{500, valid}, {206, valid}, {304, ""}, {200, "{"}, {200, `{"protocol":"vless"}`}, {200, `{"protocol":"vless","base_config":{"push_interval":true,"pull_interval":30}}`},
	} {
		var recovered atomic.Bool
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("ETag", `"one"`)
			if r.Header.Get("If-None-Match") != "" {
				w.WriteHeader(304)
				return
			}
			if recovered.Load() {
				io.WriteString(w, valid)
				return
			}
			w.WriteHeader(tc.code)
			io.WriteString(w, tc.body)
		}))
		c := testPanelClient(t, server.URL)
		ctx := context.Background()
		if _, err := c.GetNodeInfo(ctx); err == nil || c.nodeEtag != "" || c.responseBodyHash != "" {
			t.Fatalf("accepted %+v", tc)
		}
		recovered.Store(true)
		info, err := c.GetNodeInfo(ctx)
		if err != nil || info == nil || info.PushInterval != 30*time.Second || info.PullInterval != time.Minute {
			t.Fatal(err)
		}
		if info, err = c.GetNodeInfo(ctx); err != nil || info != nil {
			t.Fatal(err)
		}
		server.Close()
	}
}
func TestPanelRedirectAndLimits(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/next":
			hits.Add(1)
		case "/api/v1/server/UniProxy/user":
			w.Header().Set("Content-Length", "67108865")
			io.WriteString(w, `{"users":[]}`)
		default:
			http.Redirect(w, r, "/next", 307)
		}
	}))
	defer server.Close()
	c := testPanelClient(t, server.URL)
	if _, err := c.GetNodeInfo(context.Background()); err == nil || hits.Load() != 0 {
		t.Fatal("followed redirect")
	}
	if _, err := c.GetUserList(context.Background()); err == nil {
		t.Fatal("accepted oversized snapshot")
	}
}
