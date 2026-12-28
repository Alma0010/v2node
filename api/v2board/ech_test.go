package panel

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"

	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	xtls "github.com/xtls/xray-core/transport/internet/tls"
)

// The fixture is generated for this test by Helper::generateEchKeyPair.
func TestPanelECH(t *testing.T) {
	fixture := os.Getenv("V2NODE_ECH_FIXTURE")
	if fixture == "" {
		fixture = `{"ech_key":"ACDmDr0pKCsPHZdyOQ6J6YODnU2WtH80Gkil7svqLlgiRQBN\/g0ASVgAIAAgTPqjUk+YxoNfUJIIPL6CyxHTkwUeWg0jYsA1Z+ILL0QADAABAAEAAQACAAEAAwAScHVibGljLmV4YW1wbGUuY29tAAA=","ech_config":"AE3+DQBJWAAgACBM+qNST5jGg19Qkgg8voLLEdOTBR5aDSNiwDVn4gsvRAAMAAEAAQABAAIAAQADABJwdWJsaWMuZXhhbXBsZS5jb20AAA=="}`
	}
	var settings TlsSettings
	if err := json.Unmarshal([]byte(fixture), &settings); err != nil {
		t.Fatal(err)
	}
	settings.ECH = "custom"
	if err := settings.validateECH(); err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(settings)
	serverConfig := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(append(append([]byte(`{"protocol":"vless","tls":1,"base_config":{"push_interval":60,"pull_interval":60},"tls_settings":`), payload...), '}'))
	}))
	defer serverConfig.Close()
	info, err := testPanelClient(t, serverConfig.URL).GetNodeInfo(context.Background())
	if err != nil || info.Common.TlsSettings.ECHKey != settings.ECHKey {
		t.Fatal("node config", err)
	}
	bad := settings
	bad.ECHKey = "broken"
	if bad.validateECH() == nil {
		t.Fatal("invalid ECH key accepted")
	}
	keys, _ := base64.StdEncoding.DecodeString(info.Common.TlsSettings.ECHKey)
	changed := append([]byte(nil), keys...)
	changed[12] ^= 1
	bad.ECHKey = base64.StdEncoding.EncodeToString(changed)
	if bad.validateECH() == nil {
		t.Fatal("mismatched key accepted")
	}
	configs := keys[34:]
	cert := httptest.NewTLSServer(http.NotFoundHandler())
	defer cert.Close()
	server := &tls.Config{Certificates: cert.TLS.Certificates, MinVersion: tls.VersionTLS13}
	if err := xtls.ApplyECH(&xtls.Config{EchServerKeys: keys}, server); err != nil {
		t.Fatal(err)
	}
	for _, useECH := range []bool{true, false} {
		client := cert.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
		client.MinVersion = tls.VersionTLS13
		client.ServerName = "example.com"
		if useECH {
			client.EncryptedClientHelloConfigList = configs
		}
		a, b := net.Pipe()
		s, c := tls.Server(a, server), tls.Client(b, client)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		done := make(chan error, 1)
		go func() { done <- s.HandshakeContext(ctx) }()
		err := c.HandshakeContext(ctx)
		if err != nil {
			cancel()
			a.Close()
			b.Close()
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		cancel()
		a.Close()
		b.Close()
		if c.ConnectionState().ECHAccepted != useECH || s.ConnectionState().ServerName != "example.com" {
			t.Fatal("incorrect handshake")
		}
	}
}
