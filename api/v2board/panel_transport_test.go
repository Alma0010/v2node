package panel

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type panelRoundTripFunc func(*http.Request) (*http.Response, error)

func (f panelRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type panelTraceConn struct{ remote net.Addr }

func (c panelTraceConn) Read([]byte) (int, error)         { return 0, io.EOF }
func (c panelTraceConn) Write(p []byte) (int, error)      { return len(p), nil }
func (c panelTraceConn) Close() error                     { return nil }
func (c panelTraceConn) LocalAddr() net.Addr              { return &net.TCPAddr{} }
func (c panelTraceConn) RemoteAddr() net.Addr             { return c.remote }
func (c panelTraceConn) SetDeadline(time.Time) error      { return nil }
func (c panelTraceConn) SetReadDeadline(time.Time) error  { return nil }
func (c panelTraceConn) SetWriteDeadline(time.Time) error { return nil }

type panelTrackedBody struct {
	io.Reader
	closed bool
}

func (b *panelTrackedBody) Close() error { b.closed = true; return nil }

func panelReply(status int, body io.ReadCloser) *http.Response {
	return &http.Response{StatusCode: status, Body: body, Header: make(http.Header)}
}

func panelTraceAddress(req *http.Request, ip string) {
	if trace := httptrace.ContextClientTrace(req.Context()); trace != nil && trace.GotConn != nil {
		trace.GotConn(httptrace.GotConnInfo{Conn: panelTraceConn{remote: &net.TCPAddr{IP: net.ParseIP(ip), Port: 443}}})
	}
}

func TestPanelIPv6FailureFallsBackAndSharesPreference(t *testing.T) {
	state := &panelFallbackState{}
	primaryCalls, ipv4Calls := 0, 0
	failedBody := &panelTrackedBody{Reader: strings.NewReader("edge unavailable")}
	transport := &panelFallbackTransport{state: state,
		primary: panelRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			primaryCalls++
			panelTraceAddress(req, "2001:db8::1")
			return panelReply(520, failedBody), nil
		}),
		ipv4: panelRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			ipv4Calls++
			return panelReply(200, io.NopCloser(strings.NewReader("ok"))), nil
		}),
	}
	response, err := transport.RoundTrip(httptest.NewRequest(http.MethodGet, "https://panel.example/config", nil))
	if err != nil || response.StatusCode != 200 || !failedBody.closed || state.preferIPv4Until.Load() <= time.Now().UnixNano() {
		t.Fatal("IPv6 520 was not safely retried over IPv4")
	}
	closePanelResponse(response)
	response, err = transport.RoundTrip(httptest.NewRequest(http.MethodPost, "https://panel.example/push", strings.NewReader("body")))
	if err != nil || response.StatusCode != 200 || primaryCalls != 1 || ipv4Calls != 2 {
		t.Fatalf("POST did not use the established fallback: primary=%d ipv4=%d", primaryCalls, ipv4Calls)
	}
	closePanelResponse(response)
}

func TestPanelNeverRetriesUnsafeOrUnrelatedRequests(t *testing.T) {
	for _, tc := range []struct {
		name, method, remote string
		proxy                bool
	}{
		{"post", http.MethodPost, "2001:db8::1", false},
		{"ipv4", http.MethodGet, "192.0.2.1", false},
		{"proxy", http.MethodGet, "2001:db8::1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			transport := &panelFallbackTransport{state: &panelFallbackState{},
				primary: panelRoundTripFunc(func(req *http.Request) (*http.Response, error) {
					panelTraceAddress(req, tc.remote)
					return panelReply(520, io.NopCloser(strings.NewReader("failed"))), nil
				}),
				ipv4: panelRoundTripFunc(func(req *http.Request) (*http.Response, error) {
					calls++
					return panelReply(200, io.NopCloser(strings.NewReader("ok"))), nil
				}),
			}
			if tc.proxy {
				transport.proxy = func(*http.Request) (*url.URL, error) { return url.Parse("http://proxy.example:8080") }
			}
			response, err := transport.RoundTrip(httptest.NewRequest(tc.method, "https://panel.example/config", nil))
			if err != nil || response.StatusCode != 520 || calls != 0 || transport.state.preferIPv4Until.Load() != 0 {
				t.Fatal("request was retried or changed unrelated network policy")
			}
			closePanelResponse(response)
		})
	}
}

func TestPanelFailedFallbackPreservesOriginalResponse(t *testing.T) {
	state := &panelFallbackState{}
	fallbackBody := &panelTrackedBody{Reader: strings.NewReader("unavailable")}
	transport := &panelFallbackTransport{state: state,
		primary: panelRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			panelTraceAddress(req, "2001:db8::1")
			return panelReply(520, io.NopCloser(strings.NewReader("edge"))), nil
		}),
		ipv4: panelRoundTripFunc(func(*http.Request) (*http.Response, error) { return panelReply(503, fallbackBody), nil }),
	}
	response, err := transport.RoundTrip(httptest.NewRequest(http.MethodGet, "https://panel.example/config", nil))
	if err != nil || response.StatusCode != 520 || !fallbackBody.closed || state.preferIPv4Until.Load() != 0 {
		t.Fatal("failed IPv4 fallback masked the original error")
	}
	closePanelResponse(response)
}

func TestPanelFallbackRecoversPrimaryWithoutRetryingPost(t *testing.T) {
	state := &panelFallbackState{}
	state.preferIPv4Until.Store(time.Now().Add(time.Minute).UnixNano())
	primaryCalls := 0
	transport := &panelFallbackTransport{state: state,
		primary: panelRoundTripFunc(func(*http.Request) (*http.Response, error) {
			primaryCalls++
			return panelReply(200, io.NopCloser(strings.NewReader("ok"))), nil
		}),
		ipv4: panelRoundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("IPv4 unavailable") }),
	}
	_, err := transport.RoundTrip(httptest.NewRequest(http.MethodPost, "https://panel.example/push", strings.NewReader("body")))
	if err == nil || primaryCalls != 0 {
		t.Fatal("POST was retried after an ambiguous failure")
	}
	response, err := transport.RoundTrip(httptest.NewRequest(http.MethodGet, "https://panel.example/config", nil))
	if err != nil || response.StatusCode != 200 || primaryCalls != 1 || state.preferIPv4Until.Load() != 0 {
		t.Fatal("working primary path was not restored")
	}
	closePanelResponse(response)
}

func TestPanelFallbackUsesIPv4Transport(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer server.Close()
	state := &panelFallbackState{}
	state.preferIPv4Until.Store(time.Now().Add(time.Minute).UnixNano())
	transport := newPanelFallbackTransport(http.DefaultTransport.(*http.Transport).Clone(), state)
	defer transport.CloseIdleConnections()
	request := httptest.NewRequest(http.MethodGet, server.URL, nil)
	response, err := transport.RoundTrip(request)
	if err != nil || response.StatusCode != http.StatusNoContent {
		t.Fatalf("IPv4 transport failed: %v", err)
	}
	closePanelResponse(response)
}

func TestPanelFallbackAcrossRealDualStackListeners(t *testing.T) {
	v4, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Skipf("IPv4 loopback unavailable: %v", err)
	}
	port := v4.Addr().(*net.TCPAddr).Port
	v6, err := net.Listen("tcp6", net.JoinHostPort("::1", strconv.Itoa(port)))
	if err != nil {
		_ = v4.Close()
		t.Skipf("IPv6 loopback unavailable: %v", err)
	}
	v4Server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }))
	v4Server.Listener = v4
	v4Server.Start()
	defer v4Server.Close()
	v6Server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(520) }))
	v6Server.Listener = v6
	v6Server.Start()
	defer v6Server.Close()
	primary := http.DefaultTransport.(*http.Transport).Clone()
	primary.Proxy = nil
	primary.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp6", net.JoinHostPort("::1", strconv.Itoa(port)))
	}
	state := &panelFallbackState{}
	transport := newPanelFallbackTransport(primary, state)
	defer transport.CloseIdleConnections()
	request := httptest.NewRequest(http.MethodGet, "http://localhost:"+strconv.Itoa(port)+"/config", nil)
	response, err := transport.RoundTrip(request)
	if err != nil || response.StatusCode != 200 || state.preferIPv4Until.Load() <= time.Now().UnixNano() {
		t.Fatalf("real IPv6-to-IPv4 fallback failed: %v", err)
	}
	closePanelResponse(response)
}

func TestPanelFallbackConcurrentRequests(t *testing.T) {
	state := &panelFallbackState{}
	var failures atomic.Int32
	transport := &panelFallbackTransport{state: state,
		primary: panelRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			panelTraceAddress(req, "2001:db8::1")
			return panelReply(520, io.NopCloser(strings.NewReader("edge"))), nil
		}),
		ipv4: panelRoundTripFunc(func(*http.Request) (*http.Response, error) {
			return panelReply(200, io.NopCloser(strings.NewReader("ok"))), nil
		}),
	}
	var wg sync.WaitGroup
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			response, err := transport.RoundTrip(httptest.NewRequest(http.MethodGet, "https://panel.example/config", nil))
			if err != nil || response == nil || response.StatusCode != 200 {
				failures.Add(1)
			}
			closePanelResponse(response)
		}()
	}
	wg.Wait()
	if failures.Load() != 0 {
		t.Fatalf("%d concurrent panel reads failed", failures.Load())
	}
}
