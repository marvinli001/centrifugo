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
		if want == 200 {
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
}
