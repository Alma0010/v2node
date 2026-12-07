package panel

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"sync/atomic"
	"time"
)

const panelIPv4FallbackDuration = 10 * time.Minute

// panelFallbackState is shared by all panel clients of one configured node.
// The fallback expires so an IPv6 path that recovers is used again.
type panelFallbackState struct {
	preferIPv4Until atomic.Int64
}

type panelFallbackTransport struct {
	primary http.RoundTripper
	ipv4    http.RoundTripper
	proxy   func(*http.Request) (*url.URL, error)
	state   *panelFallbackState
}

func newPanelFallbackTransport(primary *http.Transport, state *panelFallbackState) *panelFallbackTransport {
	ipv4 := primary.Clone()
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	ipv4.DialContext = func(ctx context.Context, _ string, address string) (net.Conn, error) {
		return dialer.DialContext(ctx, "tcp4", address)
	}
	return &panelFallbackTransport{primary: primary, ipv4: ipv4, proxy: primary.Proxy, state: state}
}

func canRetryPanelRead(req *http.Request) bool {
	return req.Method == http.MethodGet && (req.Body == nil || req.Body == http.NoBody)
}

func closePanelResponse(resp *http.Response) {
	if resp != nil && resp.Body != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}
}

func (t *panelFallbackTransport) direct(req *http.Request) bool {
	if t.proxy == nil {
		return true
	}
	proxy, err := t.proxy(req)
	return err == nil && proxy == nil
}

func (t *panelFallbackTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	direct := t.direct(req)
	retryable := canRetryPanelRead(req) && direct
	if t.state.preferIPv4Until.Load() > time.Now().UnixNano() && direct {
		resp, err := t.ipv4.RoundTrip(req)
		if retryable && (err != nil || (resp != nil && resp.StatusCode >= 500)) {
			other, otherErr := t.primary.RoundTrip(req.Clone(req.Context()))
			if otherErr == nil && other != nil && other.StatusCode < 500 {
				closePanelResponse(resp)
				t.state.preferIPv4Until.Store(0)
				return other, nil
			}
			closePanelResponse(other)
		}
		return resp, err
	}

	var usedIPv6 atomic.Bool
	request := req
	if retryable {
		trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
			if addr, ok := info.Conn.RemoteAddr().(*net.TCPAddr); ok {
				usedIPv6.Store(addr.IP.To4() == nil && addr.IP.To16() != nil)
			}
		}}
		request = req.Clone(httptrace.WithClientTrace(req.Context(), trace))
	}
	resp, err := t.primary.RoundTrip(request)
	if err != nil || resp == nil || resp.StatusCode != 520 || !retryable || !usedIPv6.Load() {
		return resp, err
	}
	other, otherErr := t.ipv4.RoundTrip(req.Clone(req.Context()))
	if otherErr != nil || other == nil || other.StatusCode >= 500 {
		closePanelResponse(other)
		return resp, nil
	}
	closePanelResponse(resp)
	t.state.preferIPv4Until.Store(time.Now().Add(panelIPv4FallbackDuration).UnixNano())
	return other, nil
}

func (t *panelFallbackTransport) CloseIdleConnections() {
	if closer, ok := t.primary.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
	if closer, ok := t.ipv4.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}
