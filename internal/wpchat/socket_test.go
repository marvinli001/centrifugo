package wpchat

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

func checkSocket(t *testing.T, site *httptest.Server, origin, member string) {
	t.Helper()
	client, err := websocket.Dial("ws"+strings.TrimPrefix(site.URL, "http")+"/connection/websocket", "", origin)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	exchange := func(cmd string) map[string]any {
		t.Helper()
		if err := websocket.Message.Send(client, cmd); err != nil {
			t.Fatal(err)
		}
		var raw []byte
		if err := websocket.Message.Receive(client, &raw); err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	reply := exchange(`{"id":1,"connect":{"token":"` + member + `"}}`)
	connected, ok := reply["connect"].(map[string]any)
	if !ok {
		t.Fatalf("expected connect, got %v", reply)
	}
	subs, ok := connected["subs"].(map[string]any)
	if !ok || len(subs) != 1 || subs["global"] == nil {
		t.Fatal("missing fixed subscription")
	}
	for _, cmd := range []string{
		`{"id":2,"subscribe":{"channel":"private"}}`,
		`{"id":3,"publish":{"channel":"global","data":{"text":"forged"}}}`,
		`{"id":4,"publish":{"channel":"private","data":{"text":"dm"}}}`,
	} {
		if out := exchange(cmd); out["error"] == nil {
			t.Fatalf("client command unexpectedly allowed: %v", out)
		}
	}
}
