package panel

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPanelAliveSnapshot(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		ok     bool
	}{
		{520, `{"alive":{}}`, false}, {200, `{"alive":{}}`, true}, {200, `{"alive":{"2":3}}`, true}, {200, `{"alive":null}`, false}, {200, `{}`, false}, {200, `{"alive":{"1":-1}}`, false}, {200, "<html>", false},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(tc.status); w.Write([]byte(tc.body)) }))
		got, err := testPanelClient(t, s.URL).GetUserAlive(context.Background())
		s.Close()
		if (err == nil) != tc.ok || (got != nil) != tc.ok {
			t.Fatal(tc, err)
		}
	}
}
