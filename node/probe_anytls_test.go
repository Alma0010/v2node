package node

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	panel "github.com/wyx2685/v2node/api/v2board"
	"github.com/wyx2685/v2node/common/evidencelog"
	"github.com/wyx2685/v2node/common/format"
	"github.com/wyx2685/v2node/common/probeaudit"
	"github.com/wyx2685/v2node/conf"
	vcore "github.com/wyx2685/v2node/core"
	"github.com/wyx2685/v2node/limiter"
	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/common/protocol/tls/cert"
	xcore "github.com/xtls/xray-core/core"
	coreConf "github.com/xtls/xray-core/infra/conf"
	xtls "github.com/xtls/xray-core/transport/internet/tls"
)

func TestActualAnyTLSProbeObservationAndDisabledForwarding(t *testing.T) {
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("local-anytls-fixture"))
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
	certificate, _ := cert.MustGenerate(nil, cert.DNSNames("test.invalid"))
	pem, key := certificate.ToPEM()
	pin := sha256.Sum256(certificate.Certificate)
	certFile, keyFile := filepath.Join(t.TempDir(), "cert.pem"), filepath.Join(t.TempDir(), "key.pem")
	if err := os.WriteFile(certFile, pem, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, key, 0600); err != nil {
		t.Fatal(err)
	}
	routeBytes, _ := json.Marshal(map[string]any{"tag": "probe-loopback", "protocol": "freedom", "settings": map[string]any{
		"redirect": "127.0.0.1:" + dstPort, "finalRules": []any{map[string]any{"action": "allow", "ip": []string{"127.0.0.1/32"}}},
	}})
	route := string(routeBytes)
	info := &panel.NodeInfo{Id: 1, Type: "anytls", Tag: "probe-anytls-fixture", Security: panel.Tls, Common: &panel.CommonNode{
		ListenIP: "127.0.0.1", ServerPort: port, Network: "tcp", CertInfo: &panel.CertInfo{CertMode: "file", CertFile: certFile, KeyFile: keyFile},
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
	manager, err := server.GetUserManager(info.Tag)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for manager.GetUser(context.Background(), format.UserTag(info.Tag, user.Uuid)) == nil {
		if time.Now().After(deadline) {
			t.Fatal("AnyTLS user snapshot did not become available")
		}
		time.Sleep(10 * time.Millisecond)
	}
	collector, err := probeaudit.New(16)
	if err != nil {
		t.Fatal(err)
	}
	releaseHello := xtls.AcquireProbeHelloPort(uint16(port))
	defer releaseHello()
	observe := func(user, source, requested, sniffed, network string, port uint16, at time.Time, meta probeaudit.Metadata) {
		uid := server.ResolveProbeUser(user)
		selected := probeaudit.Selected(requested, sniffed, port)
		if meta.Policy != nil {
			host, _ := meta.Policy.Target(requested, sniffed, port)
			selected = host != ""
		}
		if selected {
			collector.ObserveWithMetadata(uid, source, requested, sniffed, network, port, at, meta)
		} else {
			collector.ObserveFingerprint(uid, source, at, meta)
		}
	}
	server.SetProbeObserver(info.Tag, observe)
	evidence, err := evidencelog.New(16)
	if err != nil {
		t.Fatal(err)
	}
	server.SetEvidenceObserver(info.Tag, func(user, source string, sourcePort uint16, target, sniffed, network string, targetPort uint16, at time.Time) {
		evidence.Observe(server.ResolveProbeUser(user), source, sourcePort, target, sniffed, network, targetPort, at)
	})
	clientJSON, _ := json.Marshal(map[string]any{"log": map[string]any{"loglevel": "warning"}, "outbounds": []any{map[string]any{
		"protocol": "anytls", "settings": map[string]any{"address": "127.0.0.1", "port": port, "password": user.Uuid},
		"streamSettings": map[string]any{"security": "tls", "tlsSettings": map[string]any{"pinnedPeerCertSha256": fmt.Sprintf("%x", pin), "serverName": "test.invalid"}},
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
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, address string) (net.Conn, error) {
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
		if err != nil || string(body) != "local-anytls-fixture" {
			t.Fatalf("local forwarding: %q %v", body, err)
		}
	}
	records := evidence.Take(16)
	if len(records) != 2 || records[0].UID != 7 || records[0].Target != "api.ip.sb" || records[0].SourcePort == 0 || records[1].UID != 7 {
		t.Fatalf("authenticated AnyTLS evidence missing: %+v", records)
	}
	server.SetEvidenceObserver(info.Tag, nil)
	got := collector.Snapshot(0)
	if len(got) != 1 || got[0].UID != 7 || got[0].Target != "api.ip.sb" || got[0].TargetSource != "requested" ||
		len(got[0].Metadata.TLSConnectionID) != 32 || len(got[0].Metadata.TLSHelloHash) != 64 ||
		got[0].Metadata.TLSHelloLimited || got[0].Metadata.ClientName != "present" {
		t.Fatalf("unexpected captured evidence: %#v", got)
	}
	server.SetProbeObserver(info.Tag, observe)
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		t.Fatal("failed to trust test certificate")
	}
	manual, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)),
		&tls.Config{RootCAs: roots, ServerName: "test.invalid"})
	if err != nil {
		t.Fatal(err)
	}
	defer manual.Close()
	_ = manual.SetDeadline(time.Now().Add(5 * time.Second))
	auth := sha256.Sum256([]byte(user.Uuid))
	if _, err := manual.Write(append(auth[:], 0, 0)); err != nil {
		t.Fatal(err)
	}
	writeFrame := func(cmd byte, stream uint32, data []byte) {
		header := make([]byte, 7)
		header[0] = cmd
		binary.BigEndian.PutUint32(header[1:5], stream)
		binary.BigEndian.PutUint16(header[5:7], uint16(len(data)))
		if _, err := manual.Write(append(header, data...)); err != nil {
			t.Fatal(err)
		}
	}
	readFrame := func() (byte, []byte) {
		header := make([]byte, 7)
		if _, err := io.ReadFull(manual, header); err != nil {
			t.Fatal(err)
		}
		body := make([]byte, binary.BigEndian.Uint16(header[5:7]))
		if _, err := io.ReadFull(manual, body); err != nil {
			t.Fatal(err)
		}
		return header[0], body
	}
	// A legitimate protocol peer may omit the self-reported client name.
	writeFrame(4, 0, []byte("v=2"))
	if cmd, _ := readFrame(); cmd != 10 {
		t.Fatalf("unexpected server settings command %d", cmd)
	}
	writeFrame(1, 1, nil)
	host := []byte("api.ip.sb")
	payload := append([]byte{3, byte(len(host))}, host...)
	payload = append(payload, 0, 80)
	payload = append(payload, []byte("GET / HTTP/1.1\r\nHost: api.ip.sb\r\nConnection: close\r\n\r\n")...)
	writeFrame(2, 1, payload)
	var response []byte
	for i := 0; i < 8 && !bytes.Contains(response, []byte("local-anytls-fixture")); i++ {
		cmd, body := readFrame()
		if cmd == 2 {
			response = append(response, body...)
		}
	}
	if !bytes.Contains(response, []byte("local-anytls-fixture")) {
		t.Fatal("manual AnyTLS forwarding did not complete")
	}
	got = collector.Snapshot(0)
	if len(got) != 2 || got[1].Metadata.ClientName != "absent" || len(got[1].Metadata.TLSHelloHash) != 64 ||
		got[1].Metadata.TLSConnectionID == got[0].Metadata.TLSConnectionID {
		t.Fatalf("missing-client observation was not bound to the new TLS connection: %#v", got)
	}
	for stream := uint32(2); stream <= 3; stream++ {
		writeFrame(1, stream, nil)
		host := []byte("ordinary.example")
		payload := append([]byte{3, byte(len(host))}, host...)
		payload = append(payload, 0, 80)
		payload = append(payload, []byte("GET / HTTP/1.1\r\nHost: ordinary.example\r\nConnection: close\r\n\r\n")...)
		writeFrame(2, stream, payload)
		var response []byte
		for i := 0; i < 12 && !bytes.Contains(response, []byte("local-anytls-fixture")); i++ {
			cmd, body := readFrame()
			if cmd == 2 {
				response = append(response, body...)
			}
		}
		if !bytes.Contains(response, []byte("local-anytls-fixture")) {
			t.Fatal("ordinary AnyTLS forwarding failed")
		}
	}
	got = collector.Snapshot(0)
	if len(got) != 3 || got[2].TargetSource != "fingerprint_only" || got[2].Target != "" ||
		got[2].DestinationIP != "" || got[2].Port != 0 || got[2].Metadata.TLSConnectionID != got[1].Metadata.TLSConnectionID {
		t.Fatalf("unselected targets must yield one destination-free record per outer connection: %#v", got)
	}

	// A new target and a newly learned combination must take effect on an
	// already established AnyTLS connection without restarting the proxy.
	dynamic, err := probeaudit.CompilePolicy(probeaudit.Policy{Version: 2, Revision: 4,
		Targets: []probeaudit.PolicyTarget{{Host: "dynamic.example", Echo: true}}})
	if err != nil {
		t.Fatal(err)
	}
	server.SetProbePolicy(info.Tag, func() *probeaudit.Policy { return dynamic })
	manual, err = tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)),
		&tls.Config{RootCAs: roots, ServerName: "test.invalid"})
	if err != nil {
		t.Fatal(err)
	}
	defer manual.Close()
	_ = manual.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := manual.Write(append(auth[:], 0, 0)); err != nil {
		t.Fatal(err)
	}
	writeFrame(4, 0, []byte("v=2\nclient=sing-anytls/0.0.11"))
	if cmd, _ := readFrame(); cmd != 10 {
		t.Fatalf("unexpected dynamic server settings command %d", cmd)
	}
	requestDynamic := func(stream uint32) {
		writeFrame(1, stream, nil)
		host := []byte("dynamic.example")
		payload := append([]byte{3, byte(len(host))}, host...)
		payload = append(payload, 0, 80)
		payload = append(payload, []byte("GET / HTTP/1.1\r\nHost: dynamic.example\r\nConnection: close\r\n\r\n")...)
		writeFrame(2, stream, payload)
		var body []byte
		for i := 0; i < 12 && !bytes.Contains(body, []byte("local-anytls-fixture")); i++ {
			cmd, part := readFrame()
			if cmd == 2 {
				body = append(body, part...)
			}
		}
		if !bytes.Contains(body, []byte("local-anytls-fixture")) {
			t.Fatal("dynamic AnyTLS forwarding failed")
		}
	}
	requestDynamic(1)
	got = collector.Snapshot(0)
	digest := sha256.Sum256([]byte("sing-anytls/0.0.11"))
	if len(got) != 4 || got[3].Metadata.Policy == nil || got[3].Metadata.Policy.Revision != 4 ||
		got[3].Metadata.ClientDigest != fmt.Sprintf("%x", digest) || got[3].Metadata.OuterJA4 == "" {
		t.Fatalf("dynamic client and outer JA4 were not captured: %#v", got)
	}
	updated, err := probeaudit.CompilePolicy(probeaudit.Policy{Version: 2, Revision: 5,
		Targets: []probeaudit.PolicyTarget{{Host: "dynamic.example", Echo: true}},
		Rules:   []probeaudit.PolicyRule{{ID: "dynamic", ClientDigest: fmt.Sprintf("%x", digest), OuterJA4: got[3].Metadata.OuterJA4}}})
	if err != nil {
		t.Fatal(err)
	}
	server.SetProbePolicy(info.Tag, func() *probeaudit.Policy { return updated })
	requestDynamic(2)
	got = collector.Snapshot(0)
	if len(got) != 5 || got[4].Metadata.Policy.Revision != 5 || len(got[4].Metadata.MatchedRules) != 1 ||
		got[4].Metadata.MatchedRules[0] != "dynamic" || got[4].Metadata.TLSConnectionID != got[3].Metadata.TLSConnectionID {
		t.Fatalf("updated rule did not match on the same connection: %#v", got)
	}
	_ = manual.Close()
	manual, err = tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)),
		&tls.Config{RootCAs: roots, ServerName: "test.invalid"})
	if err != nil {
		t.Fatal(err)
	}
	defer manual.Close()
	_ = manual.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := manual.Write(append(auth[:], 0, 0)); err != nil {
		t.Fatal(err)
	}
	writeFrame(4, 0, []byte("v=2\nclient=sing-anytls/0.0.11\nclient=sing-anytls/0.0.11"))
	if cmd, _ := readFrame(); cmd != 10 {
		t.Fatalf("unexpected duplicate-client settings command %d", cmd)
	}
	requestDynamic(1)
	got = collector.Snapshot(0)
	if len(got) != 6 || got[5].Metadata.ClientName != "present" || got[5].Metadata.ClientDigest != "" || len(got[5].Metadata.MatchedRules) != 0 {
		t.Fatalf("duplicate client names must not produce a rule match: %#v", got)
	}
}
