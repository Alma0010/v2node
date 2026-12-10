package node

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	panel "github.com/wyx2685/v2node/api/v2board"
	"github.com/wyx2685/v2node/common/probeaudit"
	"github.com/wyx2685/v2node/conf"
	vcore "github.com/wyx2685/v2node/core"
	"github.com/wyx2685/v2node/limiter"
	xnet "github.com/xtls/xray-core/common/net"
	xcore "github.com/xtls/xray-core/core"
	coreConf "github.com/xtls/xray-core/infra/conf"
)

func TestProbeReportRetryRetainsIdentityAndDoesNotAffectTraffic(t *testing.T) {
	var calls int
	var first string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/server/UniProxy/probeAudit" {
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		calls++
		body, _ := io.ReadAll(r.Body)
		if calls == 1 {
			first = string(body)
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		if first != string(body) {
			t.Error("retry changed observed event identity")
		}
		var data struct {
			Observations []panel.ProbeObservation `json:"observations"`
		}
		if err := json.Unmarshal(body, &data); err != nil || len(data.Observations) != 1 || data.Observations[0].UID != 7 {
			t.Errorf("unexpected payload %s: %v", body, err)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": true, "probe_version": 1, "batch_id": r.Header.Get("X-V2Node-Probe-Batch")})
	}))
	defer server.Close()
	api, err := panel.New(&conf.NodeConfig{APIHost: server.URL, NodeID: 1})
	if err != nil {
		t.Fatal(err)
	}
	collector, err := probeaudit.New(20)
	if err != nil {
		t.Fatal(err)
	}
	collector.Observe(7, "192.0.2.1", "api.ip.sb", "", "tcp", 443, time.Now())
	c := &Controller{apiClient: api, probeCollector: collector}
	if err := c.reportProbeObservations(context.Background()); err == nil || len(collector.Snapshot(0)) != 1 {
		t.Fatal("failed report should retain the observation")
	}
	if err := c.reportProbeObservations(context.Background()); err != nil || len(collector.Snapshot(0)) != 0 || calls != 2 {
		t.Fatalf("acknowledged retry not removed: calls=%d err=%v", calls, err)
	}
}

func TestProbeFingerprintRequiresCurrentPanelCapability(t *testing.T) {
	var requests [][]map[string]json.RawMessage
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Observations []map[string]json.RawMessage `json:"observations"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		requests = append(requests, body.Observations)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": true, "probe_version": 1, "batch_id": r.Header.Get("X-V2Node-Probe-Batch")})
	}))
	defer server.Close()
	api, err := panel.New(&conf.NodeConfig{APIHost: server.URL, NodeID: 1})
	if err != nil {
		t.Fatal(err)
	}
	collector, err := probeaudit.New(20)
	if err != nil {
		t.Fatal(err)
	}
	c := &Controller{apiClient: api, probeCollector: collector}
	meta := probeaudit.Metadata{TLSConnectionID: strings.Repeat("a", 32), TLSHelloHash: strings.Repeat("b", 64),
		ClientName: "present", AnyTLS0011: true, OuterJA4Match: true, InnerJA4Match: true}
	legacy := meta
	legacy.AnyTLS0011, legacy.OuterJA4Match, legacy.InnerJA4Match = false, false, false
	collector.ObserveWithMetadata(7, "192.0.2.1", "api.ip.sb", "", "tcp", 443, time.Now(), legacy)
	collector.ObserveFingerprint(7, "192.0.2.1", time.Now(), meta)
	if err := c.reportProbeObservations(context.Background()); err != nil || len(requests) != 1 || len(requests[0]) != 1 {
		t.Fatalf("legacy panel received incompatible samples: requests=%v err=%v", requests, err)
	}
	for _, key := range []string{"anytls_0011", "outer_ja4_match", "inner_ja4_match"} {
		if _, exists := requests[0][0][key]; exists {
			t.Fatalf("legacy request included %s", key)
		}
	}
	c.probeFingerprintEnabled.Store(true)
	meta.TLSConnectionID = strings.Repeat("c", 32)
	collector.ObserveFingerprint(7, "192.0.2.1", time.Now(), meta)
	if err := c.reportProbeObservations(context.Background()); err != nil || len(requests) != 2 || len(requests[1]) != 1 {
		t.Fatalf("capable panel did not receive fingerprint: requests=%v err=%v", requests, err)
	}
	for _, key := range []string{"anytls_0011", "outer_ja4_match", "inner_ja4_match"} {
		if string(requests[1][0][key]) != "true" {
			t.Fatalf("capable request did not include %s", key)
		}
	}
	meta.TLSConnectionID = strings.Repeat("d", 32)
	collector.ObserveFingerprint(7, "192.0.2.1", time.Now(), meta)
	c.probeFingerprintEnabled.Store(false)
	if err := c.reportProbeObservations(context.Background()); err != nil || len(requests) != 2 || len(collector.Snapshot(0)) != 0 {
		t.Fatalf("withdrawn capability retained incompatible samples: requests=%v err=%v", requests, err)
	}
}

func TestProbeReportSplitsOversizeBatchWithoutLosingSamples(t *testing.T) {
	var bodies, received int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if len(body) > probeBatchByteLimit {
			t.Errorf("batch exceeded bound: %d", len(body))
		}
		var payload struct {
			Observations []panel.ProbeObservation `json:"observations"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Error(err)
		}
		bodies++
		received += len(payload.Observations)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": true, "probe_version": 1, "batch_id": r.Header.Get("X-V2Node-Probe-Batch")})
	}))
	defer server.Close()
	api, err := panel.New(&conf.NodeConfig{APIHost: server.URL, NodeID: 1})
	if err != nil {
		t.Fatal(err)
	}
	collector, err := probeaudit.New(256)
	if err != nil {
		t.Fatal(err)
	}
	host := strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 61)
	policy, err := probeaudit.CompilePolicy(probeaudit.Policy{Version: 2, Revision: 9, Targets: []probeaudit.PolicyTarget{{Host: host}}})
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 16)
	for i := range ids {
		ids[i] = strings.Repeat("r", 30) + fmt.Sprintf("%02d", i)
	}
	meta := probeaudit.Metadata{Policy: policy, ClientName: "present", ClientDigest: strings.Repeat("a", 64),
		TLSConnectionID: strings.Repeat("b", 32), TLSHelloHash: strings.Repeat("c", 64),
		OuterJA4: "t13d1312h2_aaaaaaaaaaaa_bbbbbbbbbbbb", InnerJA4: "t13d4312h1_cccccccccccc_dddddddddddd", MatchedRules: ids}
	for i := 0; i < 128; i++ {
		collector.ObserveWithMetadata(7, "2001:db8::1", host, "", "tcp", 443, time.Now(), meta)
	}
	c := &Controller{apiClient: api, probeCollector: collector}
	c.probePolicy.Store(policy)
	c.probeFingerprintEnabled.Store(true)
	if err := c.reportProbeObservations(context.Background()); err != nil {
		t.Fatal(err)
	}
	if bodies < 2 || received != 128 || len(collector.Snapshot(0)) != 0 {
		t.Fatalf("batch splitting lost observations: requests=%d received=%d queued=%d", bodies, received, len(collector.Snapshot(0)))
	}
}

func TestProbePolicyUpdatesRetainOnlyValidSnapshots(t *testing.T) {
	c := &Controller{}
	policy := &probeaudit.Policy{Version: 2, Revision: 5, Targets: []probeaudit.PolicyTarget{{Host: "probe.example"}}}
	c.applyProbePolicy(panel.ConnectionEvidencePolicy{ProbeFingerprintVersion: 1, ProbePolicy: policy})
	if c.probePolicy.Load() == nil || c.probePolicy.Load().Revision != 5 {
		t.Fatal("valid policy was not applied")
	}
	invalid := *policy
	invalid.Version = 3
	c.applyProbePolicy(panel.ConnectionEvidencePolicy{ProbeFingerprintVersion: 1, ProbePolicy: &invalid})
	if c.probePolicy.Load().Revision != 5 {
		t.Fatal("invalid policy replaced valid snapshot")
	}
	c.applyProbePolicy(panel.ConnectionEvidencePolicy{ProbeFingerprintVersion: 1, ProbePolicyUnavailable: true})
	if c.probePolicy.Load() == nil || c.probePolicy.Load().Revision != 5 {
		t.Fatal("temporary panel failure lost valid snapshot")
	}
	c.applyProbePolicy(panel.ConnectionEvidencePolicy{ProbeFingerprintVersion: 1})
	if c.probePolicy.Load() != nil || !c.probeFingerprintEnabled.Load() {
		t.Fatal("legacy panel did not restore legacy mode")
	}
	c.applyProbePolicy(panel.ConnectionEvidencePolicy{ProbeFingerprintVersion: 1, ProbePolicy: policy})
	c.applyProbePolicy(panel.ConnectionEvidencePolicy{})
	if c.probePolicy.Load() != nil || c.probeFingerprintEnabled.Load() {
		t.Fatal("disabled panel did not withdraw capability")
	}
}

func TestActualPHPProbeEndpointDeduplicatesLostReply(t *testing.T) {
	backend := os.Getenv("V2NODE_PROBE_PANEL_FIXTURE")
	if backend == "" {
		t.Skip("set V2NODE_PROBE_PANEL_FIXTURE to the isolated loopback PHP fixture")
	}
	parsed, err := url.Parse(backend)
	if err != nil || parsed.Scheme != "http" || net.ParseIP(parsed.Hostname()) == nil || !net.ParseIP(parsed.Hostname()).IsLoopback() {
		t.Fatal("refusing a non-loopback PHP fixture")
	}
	dropped := false
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req, err := http.NewRequestWithContext(r.Context(), r.Method, backend+r.URL.RequestURI(), r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(500)
			return
		}
		req.Header = r.Header.Clone()
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Error(err)
			w.WriteHeader(502)
			return
		}
		defer response.Body.Close()
		if !dropped && r.URL.Path == "/api/v1/server/UniProxy/probeAudit" {
			dropped = true
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		for name, values := range response.Header {
			for _, value := range values {
				w.Header().Add(name, value)
			}
		}
		w.WriteHeader(response.StatusCode)
		_, _ = io.Copy(w, response.Body)
	}))
	defer proxy.Close()
	makeController := func(id int, source string, targets []string) *Controller {
		api, err := panel.New(&conf.NodeConfig{APIHost: proxy.URL, NodeID: id, Key: "fixture-token"})
		if err != nil {
			t.Fatal(err)
		}
		collector, err := probeaudit.New(10)
		if err != nil {
			t.Fatal(err)
		}
		meta := probeaudit.Metadata{TLSConnectionID: strings.Repeat("a", 32), TLSHelloHash: strings.Repeat("a", 64), ClientName: "absent"}
		if id == 4 {
			meta = probeaudit.Metadata{TLSConnectionID: strings.Repeat("b", 32), TLSHelloHash: strings.Repeat("b", 64), ClientName: "present"}
		}
		for _, target := range targets {
			collector.ObserveWithMetadata(7, source, target, "", "tcp", 443, time.Now(), meta)
		}
		return &Controller{apiClient: api, probeCollector: collector}
	}
	first := makeController(3, "192.0.2.1", []string{"api.ip.sb", "api.ipify.org", "telegram.org"})
	second := makeController(4, "198.51.100.2", []string{"twitter.com", "api.nn.ci", "ifconfig.co"})
	if err := first.reportProbeObservations(context.Background()); err == nil || !dropped {
		t.Fatal("missing simulated lost acknowledgement")
	}
	if err := first.reportProbeObservations(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := second.reportProbeObservations(context.Background()); err != nil {
		t.Fatal(err)
	}
	res, err := http.Get(backend + "/fixture/state")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var state struct {
		Windows  int `json:"windows"`
		Evidence struct {
			Connections int `json:"connections"`
			Nodes       int `json:"node_count"`
			TLSSessions int `json:"tls_session_count"`
			ClientNames struct {
				Absent  int `json:"absent"`
				Present int `json:"present"`
			} `json:"client_name_session_counts"`
		} `json:"evidence"`
	}
	if err := json.NewDecoder(res.Body).Decode(&state); err != nil {
		t.Fatal(err)
	}
	if state.Windows != 1 || state.Evidence.Connections != 6 || state.Evidence.Nodes != 2 || state.Evidence.TLSSessions != 2 ||
		state.Evidence.ClientNames.Absent != 1 || state.Evidence.ClientNames.Present != 1 {
		t.Fatalf("actual PHP endpoint lost or duplicated observations: %+v", state)
	}
}

func TestActualPHPDynamicPolicyAndReport(t *testing.T) {
	backend := os.Getenv("V2NODE_PROBE_PANEL_FIXTURE")
	if backend == "" {
		t.Skip("set V2NODE_PROBE_PANEL_FIXTURE to the isolated loopback PHP fixture")
	}
	parsed, err := url.Parse(backend)
	if err != nil || parsed.Scheme != "http" || net.ParseIP(parsed.Hostname()) == nil || !net.ParseIP(parsed.Hostname()).IsLoopback() {
		t.Fatal("refusing a non-loopback PHP fixture")
	}
	api, err := panel.New(&conf.NodeConfig{APIHost: backend, NodeID: 3, Key: "fixture-token"})
	if err != nil {
		t.Fatal(err)
	}
	response, err := api.GetConnectionEvidencePolicy(context.Background())
	if err != nil || response.ProbeFingerprintVersion != 1 || response.ProbePolicy == nil {
		t.Fatalf("dynamic policy was not negotiated: %#v %v", response, err)
	}
	policy, err := probeaudit.CompilePolicy(*response.ProbePolicy)
	if err != nil {
		t.Fatal(err)
	}
	collector, err := probeaudit.New(8)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("sing-anytls/0.0.11"))
	meta := probeaudit.Metadata{Policy: policy, ClientName: "present", ClientDigest: fmt.Sprintf("%x", digest),
		TLSConnectionID: strings.Repeat("a", 32), TLSHelloHash: strings.Repeat("b", 64),
		OuterJA4: probeaudit.ExampleOuterJA4, InnerJA4: probeaudit.ExampleInnerJA4}
	meta.MatchedRules = policy.Match(meta.ClientDigest, meta.OuterJA4, meta.InnerJA4)
	collector.ObserveWithMetadata(7, "192.0.2.1", "api.ip.sb", "", "tcp", 443, time.Now(), meta)
	c := &Controller{apiClient: api, probeCollector: collector}
	c.probePolicy.Store(policy)
	c.probeFingerprintEnabled.Store(true)
	if err := c.reportProbeObservations(context.Background()); err != nil {
		t.Fatal(err)
	}
	stateResponse, err := http.Get(backend + "/fixture/state")
	if err != nil {
		t.Fatal(err)
	}
	defer stateResponse.Body.Close()
	var state struct {
		Windows  int `json:"windows"`
		Evidence struct {
			MatchedRules []struct {
				ID       string `json:"id"`
				Revision int    `json:"revision"`
			} `json:"matched_rules"`
			Verdict string `json:"verdict"`
		} `json:"evidence"`
	}
	if err := json.NewDecoder(stateResponse.Body).Decode(&state); err != nil {
		t.Fatal(err)
	}
	if state.Windows != 1 || state.Evidence.Verdict != "observation" || len(state.Evidence.MatchedRules) != 1 ||
		state.Evidence.MatchedRules[0].ID != "example_anytls" || state.Evidence.MatchedRules[0].Revision != 0 {
		t.Fatalf("panel failed to verify dynamic evidence: %#v", state)
	}
}

func TestActualVLESSProbeObservationAndDisabledForwarding(t *testing.T) {
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("local-fixture"))
	}))
	defer destination.Close()
	_, dstPort, err := net.SplitHostPort(destination.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	inbound, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := inbound.Addr().(*net.TCPAddr).Port
	_ = inbound.Close()
	routeBytes, _ := json.Marshal(map[string]any{"tag": "probe-loopback", "protocol": "freedom", "settings": map[string]any{
		"redirect": "127.0.0.1:" + dstPort, "finalRules": []any{map[string]any{"action": "allow", "ip": []string{"127.0.0.1/32"}}},
	}})
	route := string(routeBytes)
	info := &panel.NodeInfo{Id: 1, Type: "vless", Tag: "probe-fixture", Common: &panel.CommonNode{
		ListenIP: "127.0.0.1", ServerPort: port, Network: "tcp",
		Routes: []panel.Route{{Action: "default_out", ActionValue: &route}},
	}}
	user := panel.UserInfo{Id: 7, Uuid: "a597054c-b551-4dac-afd9-0c3eb08b753f"}
	limiter.Init()
	limiter.AddLimiter(info.Type, info.Tag, []panel.UserInfo{user}, nil)
	defer limiter.DeleteLimiter(info.Tag)
	server := vcore.New(conf.New())
	if err := server.Start([]*panel.NodeInfo{info}); err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	if err := server.AddNode(info.Tag, info); err != nil {
		t.Fatal(err)
	}
	if _, err := server.AddUsers(&vcore.AddUsersParams{Tag: info.Tag, NodeInfo: info, Users: []panel.UserInfo{user}}); err != nil {
		t.Fatal(err)
	}
	collector, err := probeaudit.New(16)
	if err != nil {
		t.Fatal(err)
	}
	server.SetProbeObserver(info.Tag, func(user, source, requested, sniffed, network string, port uint16, at time.Time, meta probeaudit.Metadata) {
		collector.ObserveWithMetadata(server.ResolveProbeUser(user), source, requested, sniffed, network, port, at, meta)
	})
	clientJSON, _ := json.Marshal(map[string]any{"log": map[string]any{"loglevel": "warning"}, "outbounds": []any{map[string]any{
		"protocol": "vless", "settings": map[string]any{"vnext": []any{map[string]any{
			"address": "127.0.0.1", "port": port, "users": []any{map[string]any{"id": user.Uuid, "encryption": "none"}},
		}}},
	}}})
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
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		host, portText, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		n, err := strconv.Atoi(portText)
		if err != nil {
			return nil, err
		}
		return xcore.Dial(ctx, client, xnet.TCPDestination(xnet.ParseAddress(host), xnet.Port(n)))
	}}
	httpClient := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	for i := 0; i < 2; i++ {
		if i == 1 {
			server.SetProbeObserver(info.Tag, nil)
		}
		res, err := httpClient.Get("http://api.ip.sb/")
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if err != nil || string(body) != "local-fixture" {
			t.Fatalf("local forwarded traffic: %q %v", body, err)
		}
	}
	got := collector.Snapshot(0)
	if len(got) != 1 || got[0].UID != 7 || got[0].Target != "api.ip.sb" || got[0].TargetSource != "requested" {
		t.Fatalf("unexpected captured evidence: %#v", got)
	}
}
