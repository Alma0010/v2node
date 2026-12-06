package panel

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vmihailenco/msgpack/v5"
	"github.com/wyx2685/v2node/conf"
)

func testPanelClient(t *testing.T, serverURL string) *Client {
	t.Helper()
	retries := 0
	client, err := New(&conf.NodeConfig{APIHost: serverURL, NodeID: 1, RetryCount: &retries})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestUserSnapshotRequiresCommitAndDistinguishesEmpty(t *testing.T) {
	etag := "\"one\""
	body := []byte("{\"users\":[{\"id\":1,\"uuid\":\"first\"}]}")
	contentType := "application/json"
	var requestTags []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestTags = append(requestTags, r.Header.Get("If-None-Match"))
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write(body)
	}))
	defer server.Close()
	client := testPanelClient(t, server.URL)
	ctx := context.Background()

	first, err := client.GetUserList(ctx)
	if err != nil || first == nil || len(first.Users) != 1 {
		t.Fatalf("first snapshot = %#v, error = %v", first, err)
	}
	retry, err := client.GetUserList(ctx)
	if err != nil || retry == nil || len(retry.Users) != 1 || requestTags[1] != "" {
		t.Fatalf("uncommitted snapshot was not fetched again: %#v, %v, tags=%v", retry, err, requestTags)
	}
	client.CommitUserList(retry)
	unchanged, err := client.GetUserList(ctx)
	if err != nil || unchanged != nil || requestTags[2] != etag {
		t.Fatalf("committed snapshot should return 304: %#v, %v, tags=%v", unchanged, err, requestTags)
	}

	etag = "\"empty\""
	contentType = "application/x-msgpack"
	body, err = msgpack.Marshal(UserListBody{Users: []UserInfo{}})
	if err != nil {
		t.Fatal(err)
	}
	empty, err := client.GetUserList(ctx)
	if err != nil || empty == nil || empty.Users == nil || len(empty.Users) != 0 {
		t.Fatalf("empty snapshot = %#v, error = %v", empty, err)
	}
	client.CommitUserList(empty)
	unchanged, err = client.GetUserList(ctx)
	if err != nil || unchanged != nil {
		t.Fatalf("empty committed snapshot should return 304: %#v, %v", unchanged, err)
	}
}

func TestUserSnapshotRejectsErrorsAndMalformedResponses(t *testing.T) {
	badMsgpack, err := msgpack.Marshal(map[string]any{"other": []int{}})
	if err != nil {
		t.Fatal(err)
	}
	extraMsgpack, err := msgpack.Marshal(UserListBody{Users: []UserInfo{}})
	if err != nil {
		t.Fatal(err)
	}
	extraMsgpack = append(extraMsgpack, 0xc0)
	cases := []struct {
		name, contentType, body string
		status                  int
		raw                     []byte
	}{
		{name: "server error with valid shape", status: 500, body: "{\"users\":[]}"},
		{name: "partial response", status: 206, body: "{\"users\":[]}"},
		{name: "missing users", status: 200, body: "{}"},
		{name: "nested users", status: 200, body: "{\"data\":{\"users\":[]}}"},
		{name: "null users", status: 200, body: "{\"users\":null}"},
		{name: "truncated json", status: 200, body: "{\"users\":[]"},
		{name: "extra json", status: 200, body: "{\"users\":[]} {}"},
		{name: "empty uuid", status: 200, body: "{\"users\":[{\"id\":1,\"uuid\":\"\"}]}"},
		{name: "duplicate uuid", status: 200, body: "{\"users\":[{\"id\":1,\"uuid\":\"same\"},{\"id\":2,\"uuid\":\"same\"}]}"},
		{name: "missing msgpack users", status: 200, contentType: "application/x-msgpack", raw: badMsgpack},
		{name: "extra msgpack value", status: 200, contentType: "application/x-msgpack", raw: extraMsgpack},
		{name: "unexpected 304", status: 304},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("ETag", "\"bad\"")
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(tc.status)
				if tc.raw != nil {
					_, _ = w.Write(tc.raw)
				} else {
					_, _ = w.Write([]byte(tc.body))
				}
			}))
			defer server.Close()
			client := testPanelClient(t, server.URL)
			if update, err := client.GetUserList(context.Background()); err == nil || update != nil {
				t.Fatalf("expected rejection, got update=%#v error=%v", update, err)
			}
			if client.userEtag != "" {
				t.Fatalf("failed response advanced ETag: %q", client.userEtag)
			}
		})
	}
}
