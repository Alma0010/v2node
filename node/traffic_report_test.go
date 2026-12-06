package node

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync"
	"testing"

	panel "github.com/wyx2685/v2node/api/v2board"
	"github.com/wyx2685/v2node/common/trafficjournal"
	"github.com/wyx2685/v2node/conf"
	xnet "github.com/xtls/xray-core/common/net"
	xcore "github.com/xtls/xray-core/core"
	coreConf "github.com/xtls/xray-core/infra/conf"
)

type trafficPanelFixture struct {
	mu            sync.Mutex
	reliable      bool
	dropReply     bool
	accepted      map[string]string
	reliableCalls int
	legacyCalls   int
}

func (p *trafficPanelFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/api/v1/server/UniProxy/user":
		if p.reliable {
			_, _ = w.Write([]byte("{\"traffic_batch_version\":1}"))
		} else {
			_, _ = w.Write([]byte("{\"users\":[]}"))
		}
	case "/api/v1/server/UniProxy/pushBatch":
		p.reliableCalls++
		id := r.Header.Get("X-V2Node-Batch-ID")
		body, _ := io.ReadAll(r.Body)
		if old, ok := p.accepted[id]; ok && old != string(body) {
			w.WriteHeader(http.StatusConflict)
			return
		}
		p.accepted[id] = string(body)
		if p.dropReply {
			p.dropReply = false
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": true, "traffic_batch_version": 1, "batch_id": id})
	case "/api/v1/server/UniProxy/push":
		p.legacyCalls++
		if p.dropReply {
			p.dropReply = false
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		_, _ = w.Write([]byte("{\"data\":true}"))
	default:
		http.NotFound(w, r)
	}
}

func newTrafficFixture(t *testing.T, reliable bool) (*Controller, *trafficPanelFixture, string, string) {
	t.Helper()
	fixture := &trafficPanelFixture{reliable: reliable, accepted: make(map[string]string)}
	server := httptest.NewServer(fixture)
	t.Cleanup(server.Close)
	retries := 3
	cfg := &conf.NodeConfig{APIHost: server.URL, NodeID: 9, RetryCount: &retries}
	client, err := panel.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	journal, err := trafficjournal.Open(dir, server.URL, cfg.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	controller := &Controller{apiClient: client, trafficJournal: journal}
	t.Cleanup(func() { _ = controller.trafficJournal.Close() })
	return controller, fixture, dir, server.URL
}

func TestReliableTrafficRetriesLostAcknowledgementAfterRestart(t *testing.T) {
	c, panel, dir, url := newTrafficFixture(t, true)
	id, err := c.trafficJournal.Store([]byte("{\"5\":[12,34]}"))
	if err != nil {
		t.Fatal(err)
	}
	panel.mu.Lock()
	panel.dropReply = true
	panel.mu.Unlock()
	if err := c.sendTraffic(context.Background()); err == nil {
		t.Fatal("lost acknowledgement was reported as success")
	}
	if err := c.trafficJournal.Close(); err != nil {
		t.Fatal(err)
	}
	c.trafficJournal, err = trafficjournal.Open(dir, url, 9)
	if err != nil {
		t.Fatal(err)
	}
	panel.mu.Lock()
	panel.reliable = false
	panel.mu.Unlock()
	if err := c.sendTraffic(context.Background()); err == nil {
		t.Fatal("attempted reliable batch was downgraded to legacy")
	}
	panel.mu.Lock()
	if panel.legacyCalls != 0 || len(panel.accepted) != 1 || panel.accepted[id] != "{\"5\":[12,34]}" {
		t.Fatalf("unexpected state after lost acknowledgement: %#v", panel)
	}
	panel.reliable = true
	panel.mu.Unlock()
	if err := c.sendTraffic(context.Background()); err != nil {
		t.Fatal(err)
	}
	if batch, err := c.trafficJournal.Next(); err != nil || batch != nil {
		t.Fatalf("acknowledged batch remained: %#v, %v", batch, err)
	}
	panel.mu.Lock()
	defer panel.mu.Unlock()
	if panel.reliableCalls != 2 || len(panel.accepted) != 1 || panel.legacyCalls != 0 {
		t.Fatalf("duplicate or missing batch after retry: %#v", panel)
	}
}

func TestLegacyTrafficLostAcknowledgementIsHeld(t *testing.T) {
	c, panel, _, _ := newTrafficFixture(t, false)
	if _, err := c.trafficJournal.Store([]byte("{\"5\":[12,34]}")); err != nil {
		t.Fatal(err)
	}
	panel.mu.Lock()
	panel.dropReply = true
	panel.mu.Unlock()
	if err := c.sendTraffic(context.Background()); err == nil {
		t.Fatal("lost legacy acknowledgement was reported as success")
	}
	if err := c.sendTraffic(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n, err := c.trafficJournal.Unconfirmed(); err != nil || n != 1 {
		t.Fatalf("unconfirmed legacy batches=%d error=%v", n, err)
	}
	panel.mu.Lock()
	defer panel.mu.Unlock()
	if panel.legacyCalls != 1 {
		t.Fatalf("legacy request was automatically repeated %d times", panel.legacyCalls)
	}
}

func TestActualPanelLostAcknowledgementDoesNotDoubleCharge(t *testing.T) {
	backend := os.Getenv("V2NODE_TRAFFIC_PANEL_FIXTURE")
	if backend == "" {
		t.Skip("set V2NODE_TRAFFIC_PANEL_FIXTURE to the isolated PHP/MySQL panel")
	}
	type state struct {
		U       int64 `json:"u"`
		D       int64 `json:"d"`
		Batches int   `json:"batches"`
	}
	readState := func() state {
		t.Helper()
		r, err := http.Get(backend + "/fixture/state")
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		var s state
		if r.StatusCode != 200 || json.NewDecoder(r.Body).Decode(&s) != nil {
			t.Fatal("could not read isolated panel state")
		}
		return s
	}
	before := readState()
	dropped := false
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req, err := http.NewRequestWithContext(r.Context(), r.Method, backend+r.URL.RequestURI(), r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		req.Header = r.Header.Clone()
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		if r.URL.Path == "/api/v1/server/UniProxy/pushBatch" && res.StatusCode == 200 && !dropped {
			dropped = true
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		for key, values := range res.Header {
			for _, value := range values {
				w.Header().Add(key, value)
			}
		}
		w.WriteHeader(res.StatusCode)
		_, _ = w.Write(body)
	}))
	defer proxy.Close()
	retries := 3
	client, err := panel.New(&conf.NodeConfig{APIHost: proxy.URL, NodeID: 9, Key: "fixture-token", RetryCount: &retries})
	if err != nil {
		t.Fatal(err)
	}
	journal, err := trafficjournal.Open(t.TempDir(), proxy.URL, 9)
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	controller := &Controller{apiClient: client, trafficJournal: journal}
	if _, err := journal.Store([]byte("{\"1\":[10,20]}")); err != nil {
		t.Fatal(err)
	}
	if err := controller.sendTraffic(context.Background()); err == nil || !dropped {
		t.Fatalf("expected a lost acknowledgement, got %v", err)
	}
	if err := controller.sendTraffic(context.Background()); err != nil {
		t.Fatal(err)
	}
	accepted := readState()
	if accepted.Batches != before.Batches+1 || accepted.U != before.U || accepted.D != before.D {
		t.Fatalf("receipt not inserted exactly once before processing: before=%+v after=%+v", before, accepted)
	}
	r, err := http.Get(backend + "/fixture/process")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, r.Body)
	_ = r.Body.Close()
	if r.StatusCode != 200 {
		t.Fatalf("isolated batch processing returned %d", r.StatusCode)
	}
	after := readState()
	if after.Batches != before.Batches+1 || after.U != before.U+15 || after.D != before.D+30 {
		t.Fatalf("accounting was not applied exactly once: before=%+v after=%+v", before, after)
	}
}

func TestGracefulShutdownPersistsUnreportedConnectionTraffic(t *testing.T) {
	user := panel.UserInfo{Id: 7, Uuid: "a597054c-b551-4dac-afd9-0c3eb08b753f"}
	controller, fixture := newUserSyncController(t, []panel.UserInfo{user})
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("traffic-before-shutdown"))
	}))
	defer destination.Close()
	clientJSON, err := json.Marshal(map[string]any{
		"log": map[string]any{"loglevel": "warning"},
		"outbounds": []any{map[string]any{
			"protocol": "vless",
			"settings": map[string]any{"vnext": []any{map[string]any{
				"address": "127.0.0.1", "port": fixture.port,
				"users": []any{map[string]any{"id": user.Uuid, "encryption": "none"}},
			}}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var clientConf coreConf.Config
	if err := json.Unmarshal(clientJSON, &clientConf); err != nil {
		t.Fatal(err)
	}
	built, err := clientConf.Build()
	if err != nil {
		t.Fatal(err)
	}
	client, err := xcore.New(built)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Start(); err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	transport := &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		n, err := strconv.Atoi(port)
		if err != nil {
			return nil, err
		}
		return xcore.Dial(ctx, client, xnet.TCPDestination(xnet.ParseAddress(host), xnet.Port(n)))
	}}
	httpClient := &http.Client{Transport: transport}
	response, err := httpClient.Get(destination.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	transport.CloseIdleConnections()
	if err != nil || string(body) != "traffic-before-shutdown" {
		t.Fatalf("fixture traffic failed: %q, %v", body, err)
	}
	if err := controller.Close(); err != nil {
		t.Fatal(err)
	}
	journal, err := trafficjournal.Open(controller.conf.TrafficCacheDir, controller.conf.APIHost, controller.conf.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	batch, err := journal.Next()
	if err != nil || batch == nil {
		t.Fatalf("shutdown traffic was not saved: %#v, %v", batch, err)
	}
	var saved map[string][2]int64
	if err := json.Unmarshal(batch.Body, &saved); err != nil {
		t.Fatal(err)
	}
	if saved["7"][0] <= 0 || saved["7"][1] <= 0 {
		t.Fatalf("shutdown traffic incomplete: %#v", saved)
	}
}
