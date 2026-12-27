// Package wpchat provides a single-room mode with a closed client command surface.
package wpchat

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/centrifugal/centrifuge"
	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed schema.sql
var schema string

const room = "global"

type server struct {
	origin string
	key    []byte
	db     *pgxpool.Pool
	node   *centrifuge.Node
	write  sync.Mutex
}

type identity struct {
	jwt.RegisteredClaims
	Name    string `json:"name"`
	Badge   string `json:"badge"`
	Admin   bool   `json:"admin"`
	NewUser bool   `json:"newUser"`
	Blocked bool   `json:"blocked"`
}

func (s *server) verify(raw, audience string) (*identity, error) {
	id := new(identity)
	_, err := jwt.ParseWithClaims(raw, id, func(*jwt.Token) (any, error) {
		return s.key, nil
	}, jwt.WithValidMethods([]string{"HS256"}), jwt.WithIssuer(s.origin),
		jwt.WithAudience(audience), jwt.WithExpirationRequired(), jwt.WithIssuedAt())
	uid, parseErr := strconv.ParseUint(id.Subject, 10, 64)
	if err != nil || parseErr != nil || uid == 0 || strconv.FormatUint(uid, 10) != id.Subject ||
		id.IssuedAt == nil || id.ExpiresAt == nil || id.ExpiresAt.Sub(id.IssuedAt.Time) > 3*time.Minute ||
		(audience == "wp-chat" && (id.Name == "" || len(id.Name) > 512 || len(id.Badge) > 128)) {
		return nil, errors.New("invalid credentials")
	}
	return id, nil
}

func (s *server) member(ctx context.Context, raw string) (*identity, error) {
	id, err := s.verify(raw, "wp-chat")
	if err != nil {
		return nil, centrifuge.DisconnectInvalidToken
	}
	var denied bool
	err = s.db.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM chat_users WHERE uid=$1 AND (banned OR blocked))", id.Subject).Scan(&denied)
	if err != nil {
		return nil, centrifuge.DisconnectServerError
	}
	if denied {
		return nil, centrifuge.DisconnectPermissionDenied
	}
	return id, nil
}

func (s *server) routes() http.Handler {
	s.node.OnConnecting(func(ctx context.Context, e centrifuge.ConnectEvent) (centrifuge.ConnectReply, error) {
		id, err := s.member(ctx, e.Token)
		if err != nil {
			return centrifuge.ConnectReply{}, err
		}
		return centrifuge.ConnectReply{
			Credentials:       &centrifuge.Credentials{UserID: id.Subject, ExpireAt: id.ExpiresAt.Unix()},
			ClientSideRefresh: true,
			Subscriptions:     map[string]centrifuge.SubscribeOptions{room: {}},
		}, nil
	})
	s.node.OnConnect(func(c *centrifuge.Client) {
		c.OnRefresh(func(e centrifuge.RefreshEvent, cb centrifuge.RefreshCallback) {
			id, err := s.member(c.Context(), e.Token)
			if err != nil || id.Subject != c.UserID() {
				cb(centrifuge.RefreshReply{}, centrifuge.DisconnectPermissionDenied)
				return
			}
			cb(centrifuge.RefreshReply{ExpireAt: id.ExpiresAt.Unix()}, nil)
		})
	})

	mux := http.NewServeMux()
	mux.Handle("GET /connection/websocket", centrifuge.NewWebsocketHandler(s.node, centrifuge.WebsocketConfig{
		CheckOrigin:      func(r *http.Request) bool { return r.Header.Get("Origin") == s.origin },
		MessageSizeLimit: 8192,
	}))
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		if s.db.Ping(r.Context()) != nil {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(204)
	})
	mux.HandleFunc("GET /v1/room", s.api(s.history, false))
	mux.HandleFunc("POST /v1/messages", s.api(s.send, true))
	mux.HandleFunc("POST /v1/limits", s.api(s.setLimit, true))
	mux.HandleFunc("POST /v1/action", s.api(s.action, true))
	mux.HandleFunc("GET /v1/moderation", s.api(s.moderation, false))
	mux.HandleFunc("POST /v1/access", s.api(s.access, true))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") == s.origin {
			w.Header().Set("Access-Control-Allow-Origin", s.origin)
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST")
			w.Header().Set("Vary", "Origin")
			if r.Method == "OPTIONS" {
				w.WriteHeader(204)
				return
			}
		} else if r.Header.Get("Origin") != "" {
			w.WriteHeader(403)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func Run() error {
	origin := os.Getenv("WP_ORIGIN")
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" || u.Scheme+"://"+u.Host != origin ||
		(u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1"))) {
		return errors.New("set WP_ORIGIN to the site's HTTPS origin without a trailing slash")
	}
	key := os.Getenv("WP_CHAT_SECRET")
	if len(strings.TrimSpace(key)) < 32 || os.Getenv("DATABASE_URL") == "" {
		return errors.New("set DATABASE_URL and WP_CHAT_SECRET (at least 32 random bytes)")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	db, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		return errors.New("invalid DATABASE_URL")
	}
	defer db.Close()
	if _, err := db.Exec(ctx, schema); err != nil {
		return fmt.Errorf("initialize chat: %w", err)
	}
	node, err := centrifuge.New(centrifuge.Config{UserConnectionLimit: 8, ClientExpiredCloseDelay: 5 * time.Second})
	if err != nil {
		return err
	}
	s := &server{origin: origin, key: []byte(key), db: db, node: node}
	httpd := &http.Server{Addr: ":8000", Handler: s.routes(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: time.Minute}
	if err := node.Run(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- httpd.ListenAndServe() }()
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	for {
		if _, err := db.Exec(ctx, "DELETE FROM chat_messages WHERE sent < now() - interval '30 days'"); err != nil {
			log.Printf("retention: %v", err)
		}
		select {
		case err := <-done:
			return err
		case <-ctx.Done():
			end, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			return errors.Join(httpd.Shutdown(end), node.Shutdown(end))
		case <-tick.C:
		}
	}
}
