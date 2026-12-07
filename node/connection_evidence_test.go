package node

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	"github.com/wyx2685/v2node/common/evidencelog"
	"github.com/wyx2685/v2node/conf"
	vcore "github.com/wyx2685/v2node/core"
	"github.com/wyx2685/v2node/core/app/dispatcher"
	"github.com/xtls/xray-core/features/routing"
)

func TestEvidenceBatchRetryPreservesBodyAndCapacity(t *testing.T) {
	collector, _ := evidencelog.New(2)
	collector.Observe(7, "192.0.2.1", 43210, "example.org", "", "tcp", 443, time.Now())
	records := collector.Take(10)
	first, err := makeEvidenceBatch(collector, records)
	if err != nil {
		t.Fatal(err)
	}
	collector.Observe(8, "192.0.2.2", 9, "second.example", "", "udp", 53, time.Now())
	retry := collector.Take(10)
	if first.id == "" || len(first.body) == 0 || len(retry) != 1 || retry[0].Sequence != records[0].Sequence {
		t.Fatal("retry changed the batch")
	}
	if err := collector.Acknowledge(retry); err != nil {
		t.Fatal(err)
	}
	if next := collector.Take(10); len(next) != 1 || next[0].UID != 8 {
		t.Fatalf("next batch: %+v", next)
	}
}

func TestCloseRemovesObserverRegisteredDuringCancellation(t *testing.T) {
	server := vcore.New(conf.New())
	if err := server.Start(nil); err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	client, err := panel.New(&conf.NodeConfig{APIHost: "http://127.0.0.1:1", NodeID: 1, Key: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	const tag = "evidence-close-fixture"
	c := &Controller{server: server, apiClient: client, tag: tag}
	cancelled := make(chan struct{})
	c.evidenceCancel = func() { close(cancelled) }
	c.evidenceWait.Add(1)
	go func() {
		defer c.evidenceWait.Done()
		<-cancelled
		// Model a successful policy response registering just after Close's
		// first removal and before the worker exits.
		server.SetEvidenceObserver(tag, func(string, string, uint16, string, string, string, uint16, time.Time) {})
	}()
	_ = c.Close() // This isolated core has no inbound to remove.
	d := server.Server.GetFeature(routing.DispatcherType()).(*dispatcher.DefaultDispatcher)
	if _, exists := d.EvidenceObservers.Load(tag); exists {
		t.Fatal("observer remained installed after the worker stopped")
	}
}

func TestEvidencePolicyAndReportUseSeparateAuthenticatedHTTP(t *testing.T) {
	var reports int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("token") != "" || r.URL.Query().Get("node_id") != "4" {
			t.Error("unsafe node query parameters")
		}
		switch r.URL.Path {
		case "/api/v1/server/UniProxy/connectionEvidencePolicy":
			if r.Header.Get("X-V2Node-Token") != "fixture-token" {
				t.Error("missing node authentication")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"version": 1, "enabled": true, "ticket": "fixture-ticket"})
		case "/api/v1/server/UniProxy/connectionEvidence":
			reports++
			if r.Header.Get("X-V2Node-Token") != "" {
				t.Error("unexpected node token in evidence report")
			}
			if r.Header.Get("X-V2Node-Evidence-Ticket") != "fixture-ticket" {
				t.Error("missing ticket")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": true, "version": 1, "batch_id": r.Header.Get("X-V2Node-Evidence-Batch")})
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	client, err := panel.New(&conf.NodeConfig{APIHost: server.URL, NodeID: 4, Key: "fixture-token"})
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseConnectionEvidence()
	policy, err := client.GetConnectionEvidencePolicy(context.Background())
	if err != nil || !policy.Enabled || policy.Ticket == "" {
		t.Fatalf("policy: %+v %v", policy, err)
	}
	if err := client.ReportConnectionEvidence(context.Background(), "fixture-id", policy.Ticket, []byte(`{}`)); err != nil || reports != 1 {
		t.Fatalf("report %d %v", reports, err)
	}
}

func TestActualPHPConnectionEvidencePolicyUsesHeaderAndSiteTicket(t *testing.T) {
	backend := os.Getenv("V2NODE_PROBE_PANEL_FIXTURE")
	if backend == "" {
		t.Skip("set V2NODE_PROBE_PANEL_FIXTURE to the isolated loopback PHP fixture")
	}
	parsed, err := url.Parse(backend)
	if err != nil || parsed.Scheme != "http" || net.ParseIP(parsed.Hostname()) == nil || !net.ParseIP(parsed.Hostname()).IsLoopback() {
		t.Fatal("refusing non-loopback fixture")
	}
	client, err := panel.New(&conf.NodeConfig{APIHost: backend, NodeID: 3, Key: "fixture-token"})
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseConnectionEvidence()
	policy, err := client.GetConnectionEvidencePolicy(context.Background())
	if err != nil || !policy.Enabled {
		t.Fatalf("policy unavailable: %+v %v", policy, err)
	}
	parts := strings.Split(policy.Ticket, ".")
	if len(parts) != 2 {
		t.Fatal("invalid ticket")
	}
	expires, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || expires < time.Now().Unix() || expires > time.Now().Unix()+300 {
		t.Fatal("incorrect ticket expiry")
	}
	key, _ := hex.DecodeString(strings.Repeat("a1", 32))
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("evidence-v1\n3\n" + parts[0]))
	if hex.EncodeToString(mac.Sum(nil)) != parts[1] {
		t.Fatal("ticket does not match isolated site key")
	}
	other, err := panel.New(&conf.NodeConfig{APIHost: backend, NodeID: 4, Key: "fixture-token"})
	if err != nil {
		t.Fatal(err)
	}
	defer other.CloseConnectionEvidence()
	policy, err = other.GetConnectionEvidencePolicy(context.Background())
	if err != nil || policy.Enabled {
		t.Fatalf("outside pilot received a ticket: %+v %v", policy, err)
	}
}
