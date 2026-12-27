package wpchat

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/centrifugal/centrifuge"
	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestRoom(t *testing.T) {
	dsn := os.Getenv("CHAT_TEST_DATABASE")
	if dsn == "" {
		t.Skip("requires a fresh ephemeral PostgreSQL database")
	}
	ctx := t.Context()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(ctx, schema); err != nil {
		t.Fatal(err)
	}
	n, err := centrifuge.New(centrifuge.Config{})
	if err != nil {
		t.Fatal(err)
	}
	s := server{db: db, node: n, origin: "https://example.org", key: make([]byte, 32)}
	handler := s.routes()
	if err = n.Run(); err != nil {
		t.Fatal(err)
	}
	defer n.Shutdown(ctx)
	token := func(uid string, ttl int, aud string) string {
		now := time.Now().Unix()
		value, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
			"iss": s.origin, "aud": aud, "iat": now, "exp": now + int64(ttl), "sub": uid, "name": "会员", "admin": uid == "1",
		}).SignedString(s.key)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	member, admin := token("2", 120, "wp-chat"), token("1", 120, "wp-chat")
	site := httptest.NewServer(handler)
	defer site.Close()
	checkSocket(t, site, s.origin, member)
	call := func(auth, path, body string, want int) result {
		t.Helper()
		method := "POST"
		if body == "" {
			method = "GET"
		}
		req := httptest.NewRequest(method, "/v1/"+path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+auth)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s: want %d, got %d %s", path, body, want, w.Code, w.Body)
		}
		var out result
		if want == 200 || w.Body.Len() > 0 {
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
		}
		return out
	}
	for _, bad := range []string{"", token("1", -1, "wp-chat"), token("1", 500, "wp-chat"), token("1", 60, "wp-access")} {
		call(bad, "room", "", 401)
	}
	for _, bad := range []string{`{"text":" ","image":"x"}`, `{"text":"hi","to":"2"}`, `{"text":"hi","channel":"group"}`, `{"text":" "}`} {
		call(member, "messages", bad, 400)
	}
	call(member, "messages", `{"text":"你好 👩🏻‍💻"}`, 200)
	call(member, "messages", `{"text":"hi"}`, 429)
	call(member, "action", `{"action":"lock"}`, 403)
	call(member, "action", `{"action":"report","id":1}`, 200)
	call(member, "moderation", "", 403)
	if len(call(admin, "moderation", "", 200)["reports"].([]any)) != 1 {
		t.Fatal("missing report")
	}
	call(admin, "messages", `{"text":"hello","reply":1}`, 200)
	call(admin, "action", `{"action":"pin","id":1}`, 200)
	call(admin, "action", `{"action":"lock"}`, 200)
	call(member, "messages", `{"text":"hi"}`, 403)
	call(admin, "action", `{"action":"unlock"}`, 200)
	call(admin, "action", `{"action":"mute","user":"2"}`, 200)
	call(member, "messages", `{"text":"hi"}`, 403)
	call(admin, "action", `{"action":"ban","user":"2"}`, 200)
	call(member, "room", "", 403)
	call(admin, "action", `{"action":"restore","user":"2"}`, 200)
	call(admin, "action", `{"action":"delete","id":1}`, 200)
	history := call(member, "room", "", 200)
	if len(history["messages"].([]any)) != 1 || len(history["pins"].([]any)) != 0 {
		t.Fatal("delete did not clear pin and history")
	}
	daily := func(auth string, limit, used int) {
		t.Helper()
		q := call(auth, "room", "", 200)["quota"].(map[string]any)
		if q["limit"] != float64(limit) || q["used"] != float64(used) || q["resetIn"].(float64) <= 0 || q["resetIn"].(float64) > 86400 {
			t.Fatalf("expected limit %d used %d, got %+v", limit, used, q)
		}
	}
	exec := func(query string) {
		t.Helper()
		if _, err := db.Exec(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	daily(member, 0, 1) // Deleted messages still count.
	call(member, "limits", `{"scope":"room","limit":1}`, 403)
	for _, bad := range []string{`{"scope":"room"}`, `{"scope":"user","user":"01","limit":1}`, `{"scope":"user","user":"2","limit":-1}`, `{"scope":"room","limit":1.5}`, `{"scope":"room","limit":1000001}`, `{"scope":"room","user":"2","limit":2}`} {
		call(admin, "limits", bad, 400)
	}
	call(admin, "limits", `{"scope":"room","limit":1}`, 200)
	daily(member, 1, 1)
	daily(admin, 1, 1)
	daily(token("3", 120, "wp-chat"), 1, 0)
	if call(member, "messages", `{"text":"blocked"}`, 429)["error"] != "daily_limit" {
		t.Fatal("expected quota refusal")
	}
	call(admin, "limits", `{"scope":"user","user":"2","limit":2}`, 200)
	daily(member, 2, 1)
	exec("UPDATE chat_users SET last_sent=now()-interval '15 seconds' WHERE uid='2'")
	call(member, "messages", `{"text":"bad reply","reply":42}`, 404)
	daily(member, 2, 1)
	call(member, "messages", `{"text":"last"}`, 200)
	daily(member, 2, 2)
	call(admin, "limits", `{"scope":"user","user":"2","limit":0}`, 200)
	daily(member, 0, 2)
	if call(admin, "moderation", "", 200)["overrides"].([]any)[0].(map[string]any)["used"] != float64(2) {
		t.Fatal("missing override")
	}
	call(admin, "limits", `{"scope":"inherit","user":"2"}`, 200)
	daily(member, 1, 2)
	exec("UPDATE chat_users SET last_sent=date_trunc('day',now(),'Asia/Shanghai')-interval '1 hour' WHERE uid='2'")
	daily(member, 1, 0)
	call(member, "messages", `{"text":"tomorrow"}`, 200)
	daily(member, 1, 1)
	call(admin, "limits", `{"scope":"user","user":"4","limit":1}`, 200)
	first := token("4", 120, "wp-chat")
	codes := make(chan int, 2)
	for range 2 {
		go func() {
			req := httptest.NewRequest("POST", "/v1/messages", bytes.NewBufferString(`{"text":"only one"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+first)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			codes <- w.Code
		}()
	}
	if a, b := <-codes, <-codes; !(a == 200 && b == 429 || a == 429 && b == 200) {
		t.Fatalf("unexpected concurrent responses %d, %d", a, b)
	}
	daily(first, 1, 1)
	exec(schema)
	daily(member, 1, 1)
	exec("ALTER TABLE chat_users DROP COLUMN daily_sent, DROP COLUMN daily_limit; ALTER TABLE chat_room DROP COLUMN daily_limit")
	exec(schema)
	daily(admin, 0, 1)
	daily(member, 0, 2)
}
