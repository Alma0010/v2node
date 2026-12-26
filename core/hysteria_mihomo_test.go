package core

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	panel "github.com/wyx2685/v2node/api/v2board"
	"github.com/wyx2685/v2node/conf"
	"github.com/wyx2685/v2node/limiter"
	"github.com/xtls/xray-core/common/protocol/tls/cert"
	"github.com/xtls/xray-core/common/uuid"
)

func TestMihomoQUICForwarding(t *testing.T) {
	binaryPath := os.Getenv("V2NODE_MIHOMO_TEST_BINARY")
	if binaryPath == "" {
		if os.Getenv("V2NODE_REQUIRE_MIHOMO_TEST") == "1" {
			t.Fatal("The pinned mihomo client is required in CI")
		}
		t.Skip("Set V2NODE_MIHOMO_TEST_BINARY to run the cross-client test")
	}
	for _, tc := range []struct {
		name             string
		serverRate       int
		clientRate       bool
		ignoreClientRate bool
	}{
		{"tuic", 0, false, false},
		{"no-rates", 0, false, false},
		{"client-rate", 0, true, false},
		{"server-rate", 40, true, false},
		{"ignore-client-rate", 0, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			httpTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "hy2-tcp-ok") }))
			t.Cleanup(httpTarget.Close)

			echo, err := net.ListenPacket("udp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = echo.Close() })
			go func() {
				packet := make([]byte, 4096)
				for {
					n, address, err := echo.ReadFrom(packet)
					if err != nil {
						return
					}
					_, _ = echo.WriteTo(packet[:n], address)
				}
			}()
			udpPort := echo.LocalAddr().(*net.UDPAddr).Port

			listener, err := net.ListenPacket("udp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			nodePort := listener.LocalAddr().(*net.UDPAddr).Port
			_ = listener.Close()

			certificate, _ := cert.MustGenerate(nil, cert.DNSNames("test.invalid"))
			pem, key := certificate.ToPEM()
			directory := t.TempDir()
			certPath, keyPath := filepath.Join(directory, "cert.pem"), filepath.Join(directory, "key.pem")
			if err := os.WriteFile(certPath, pem, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(keyPath, key, 0600); err != nil {
				t.Fatal(err)
			}

			id := uuid.New()
			user := panel.UserInfo{Id: 1, Uuid: id.String()}
			outbound := `{"tag":"hy2-loopback","protocol":"freedom","settings":{"finalRules":[{"action":"allow","ip":["127.0.0.1/32"]}]}}`
			node := &panel.NodeInfo{Id: 1, Type: "hysteria2", Security: panel.Tls, Tag: "hy2-fixture", Common: &panel.CommonNode{
				ListenIP: "127.0.0.1", ServerPort: nodePort, UpMbps: tc.serverRate, DownMbps: tc.serverRate, Ignore_Client_Bandwidth: tc.ignoreClientRate,
				CertInfo: &panel.CertInfo{CertMode: "file", CertFile: certPath, KeyFile: keyPath},
				Routes:   []panel.Route{{Action: "default_out", ActionValue: &outbound}},
			}}
			if tc.name == "tuic" {
				node.Type = "tuic"
				node.Common.CongestionControl = "cubic"
			}
			limiter.Init()
			devices := limiter.AddLimiter(node.Type, node.Tag, []panel.UserInfo{user}, map[int]int{}, 1)
			t.Cleanup(func() { limiter.DeleteLimiter(node.Tag) })
			config := conf.New()
			config.LogConfig.Level = "warning"
			server := New(config)
			if err := server.Start([]*panel.NodeInfo{node}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = server.Close() })
			if err := server.AddNode(node.Tag, node); err != nil {
				t.Fatal(err)
			}
			if _, err := server.AddUsers(&AddUsersParams{Tag: node.Tag, Users: []panel.UserInfo{user}, NodeInfo: node}); err != nil {
				t.Fatal(err)
			}

			mixedPort, controllerPort := mihomoTestPort(t), mihomoTestPort(t)
			controllerAddress := net.JoinHostPort("127.0.0.1", strconv.Itoa(controllerPort))
			secret := "fixture-" + user.Uuid
			proxy := map[string]any{
				"name": "fixture", "type": node.Type, "server": "127.0.0.1", "port": nodePort,
				"password": user.Uuid, "sni": "test.invalid", "skip-cert-verify": true, "udp": true,
			}
			if node.Type == "tuic" {
				proxy["uuid"] = user.Uuid
				proxy["alpn"] = []string{"h3"}
				proxy["udp-relay-mode"] = "native"
			}
			if tc.clientRate {
				proxy["up"], proxy["down"] = "30 Mbps", "30 Mbps"
			}
			clientConfig := map[string]any{
				"mixed-port": mixedPort, "allow-lan": false, "bind-address": "127.0.0.1",
				"mode": "rule", "log-level": "warning", "ipv6": false,
				"external-controller": controllerAddress, "secret": secret,
				"tun": map[string]any{"enable": false}, "dns": map[string]any{"enable": false},
				"ntp": map[string]any{"enable": false}, "geo-auto-update": false,
				"proxies": []any{proxy}, "rules": []string{"MATCH,fixture"},
			}
			data, err := json.Marshal(clientConfig)
			if err != nil {
				t.Fatal(err)
			}
			configPath := filepath.Join(directory, "config.yaml")
			if err := os.WriteFile(configPath, data, 0600); err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			command := exec.Command(binaryPath, "-d", directory, "-f", configPath)
			configureMihomoTestProcess(command)
			command.Stdout, command.Stderr = &logs, &logs
			if err := command.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = command.Process.Kill(); _ = command.Wait() })
			testLogs := func() string { _ = command.Process.Kill(); _ = command.Wait(); return logs.String() }
			controller := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 200 * time.Millisecond}
			ready := false
			for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
				request, _ := http.NewRequest(http.MethodGet, "http://"+controllerAddress+"/version", nil)
				request.Header.Set("Authorization", "Bearer "+secret)
				response, err := controller.Do(request)
				if err == nil {
					_ = response.Body.Close()
					ready = response.StatusCode == http.StatusOK
				}
				if ready {
					break
				}
				time.Sleep(25 * time.Millisecond)
			}
			if !ready {
				t.Fatalf("mihomo did not start: %s", testLogs())
			}
			controller.Timeout = 5 * time.Second
			t.Cleanup(controller.CloseIdleConnections)
			reloadBody, _ := json.Marshal(map[string]string{"payload": string(data)})
			reload, _ := http.NewRequest(http.MethodPut, "http://"+controllerAddress+"/configs", bytes.NewReader(reloadBody))
			reload.Header.Set("Authorization", "Bearer "+secret)
			reload.Header.Set("Content-Type", "application/json")
			response, err := controller.Do(reload)
			if err != nil {
				t.Fatal(err)
			}
			_ = response.Body.Close()
			if response.StatusCode != http.StatusNoContent {
				t.Fatalf("mihomo config: %s", response.Status)
			}

			mixedAddress := net.JoinHostPort("127.0.0.1", strconv.Itoa(mixedPort))
			proxyURL, _ := url.Parse("http://" + mixedAddress)
			transport := &http.Transport{Proxy: http.ProxyURL(proxyURL)}
			t.Cleanup(transport.CloseIdleConnections)
			client := &http.Client{Transport: transport, Timeout: 6 * time.Second}
			response, err = client.Get(httpTarget.URL)
			if err != nil {
				t.Fatalf("HY2 TCP: %v; %s", err, testLogs())
			}
			body, err := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err != nil || string(body) != "hy2-tcp-ok" {
				t.Fatalf("HY2 TCP response %q: %v", body, err)
			}

			control, err := net.DialTimeout("tcp", mixedAddress, 5*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer control.Close()
			_ = control.SetDeadline(time.Now().Add(8 * time.Second))
			if _, err := control.Write([]byte{5, 1, 0}); err != nil {
				t.Fatal(err)
			}
			greeting := make([]byte, 2)
			if _, err := io.ReadFull(control, greeting); err != nil || !bytes.Equal(greeting, []byte{5, 0}) {
				t.Fatalf("SOCKS greeting: %x %v", greeting, err)
			}
			if _, err := control.Write([]byte{5, 3, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
				t.Fatal(err)
			}
			reply := make([]byte, 10)
			if _, err := io.ReadFull(control, reply); err != nil || reply[1] != 0 || reply[3] != 1 {
				t.Fatalf("SOCKS associate: %x %v", reply, err)
			}
			relayPort := int(binary.BigEndian.Uint16(reply[8:10]))
			relay := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: relayPort}
			udp, err := net.ListenPacket("udp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer udp.Close()
			_ = udp.SetDeadline(time.Now().Add(8 * time.Second))
			payload := bytes.Repeat([]byte("hy2-udp"), 185)
			packet := []byte{0, 0, 0, 1, 127, 0, 0, 1, byte(udpPort >> 8), byte(udpPort)}
			packet = append(packet, payload...)
			if _, err := udp.WriteTo(packet, relay); err != nil {
				t.Fatal(err)
			}
			result := make([]byte, 4096)
			n, _, err := udp.ReadFrom(result)
			if err != nil {
				t.Fatalf("HY2 UDP: %v; %s", err, testLogs())
			}
			if n < 10 || !bytes.Equal(result[10:n], payload) {
				t.Fatalf("HY2 UDP returned %d bytes", n)
			}
			if got, err := devices.GetOnlineDevice(); err != nil || len(*got) != 1 || (*got)[0].UID != user.Id || (*got)[0].IP != "127.0.0.1" {
				t.Fatalf("QUIC online device: %v, %v", got, err)
			}
		})
	}
}
