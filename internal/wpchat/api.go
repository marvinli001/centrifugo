package wpchat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/centrifugal/centrifuge"
	"github.com/jackc/pgx/v5"
)

type result = map[string]any
type endpoint func(*http.Request, *identity) (result, error)
type problem struct {
	status int
	code   string
}

func (p problem) Error() string { return p.code }

var (
	invalid = problem{400, "invalid"}
	denied  = problem{403, "forbidden"}
	missing = problem{404, "missing"}
)

func (s *server) api(fn endpoint, write bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || len(raw) > 4096 {
			w.WriteHeader(401)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		r = r.WithContext(ctx)
		if write {
			kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if kind != "application/json" {
				w.WriteHeader(415)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 8192)
		}
		var id *identity
		var err error
		if r.URL.Path == "/v1/access" {
			id, err = s.verify(raw, "wp-access")
		} else {
			id, err = s.member(ctx, raw)
		}
		if err != nil {
			status := 401
			if errors.Is(err, centrifuge.DisconnectPermissionDenied) {
				status = 403
			} else if errors.Is(err, centrifuge.DisconnectServerError) {
				status = 503
			}
			w.WriteHeader(status)
			return
		}
		data, err := fn(r, id)
		if err != nil {
			p, ok := err.(problem)
			if !ok {
				log.Printf("chat %s: %v", r.URL.Path, err)
				p = problem{500, "internal"}
			}
			w.WriteHeader(p.status)
			data = result{"error": p.code}
		}
		if data == nil {
			data = result{"ok": true}
		}
		_ = json.NewEncoder(w).Encode(data)
	}
}

func decode(r *http.Request, v any) bool {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	return d.Decode(v) == nil && d.Decode(new(any)) == io.EOF
}

type message struct {
	ID    int64     `json:"id"`
	User  string    `json:"user"`
	Name  string    `json:"name"`
	Badge string    `json:"badge"`
	Text  string    `json:"text"`
	Sent  time.Time `json:"sent"`
	Reply int64     `json:"reply"`
}

const fields = "id, uid, name, badge, body, sent, coalesce(reply,0)"
const recent = "sent >= now() - interval '30 days'"

func (s *server) messages(ctx context.Context, condition string, args ...any) ([]message, error) {
	rows, err := s.db.Query(ctx, "SELECT "+fields+" FROM chat_messages WHERE "+recent+" AND "+condition, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[message])
}

func (s *server) history(r *http.Request, id *identity) (result, error) {
	before := int64(1<<63 - 1)
	if raw := r.URL.Query().Get("before"); raw != "" {
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || value < 1 {
			return nil, invalid
		}
		before = value
	}
	ctx := r.Context()
	list, err := s.messages(ctx, "id < $1 ORDER BY id DESC LIMIT 60", before)
	if err != nil {
		return nil, err
	}
	var locked, muted bool
	var quota allowance
	err = s.db.QueryRow(ctx, `SELECT locked, coalesce(muted_until>now(),false),
		coalesce(u.daily_limit,r.daily_limit), `+usedToday+`,
		ceil(extract(epoch FROM (`+dayStart+` + interval '24 hours' - now())))::int
		FROM chat_room r LEFT JOIN chat_users u ON u.uid=$1`, id.Subject).
		Scan(&locked, &muted, &quota.Limit, &quota.Used, &quota.ResetIn)
	if err != nil {
		return nil, err
	}
	pin, err := s.messages(ctx, "id=(SELECT pin FROM chat_room)")
	return result{"messages": list, "locked": locked, "muted": muted, "pins": pin, "quota": quota}, err
}

func (s *server) publish(event result) {
	data, err := json.Marshal(event)
	if err == nil {
		_, err = s.node.Publish(room, data)
	}
	if err != nil {
		log.Printf("broadcast: %v", err)
	}
}

func validText(text string) bool {
	if text == "" || utf8.RuneCountInString(text) > 500 || strings.Count(text, "\n") > 12 {
		return false
	}
	visible := false
	for _, c := range text {
		if unicode.IsControl(c) && c != '\n' || c >= 0x202a && c <= 0x202e {
			return false
		}
		visible = visible || unicode.IsGraphic(c) && !unicode.IsSpace(c)
	}
	return visible
}

func (s *server) send(r *http.Request, id *identity) (result, error) {
	var input struct {
		Text  string `json:"text"`
		Reply int64  `json:"reply"`
	}
	if !decode(r, &input) {
		return nil, invalid
	}
	input.Text = strings.TrimSpace(strings.ReplaceAll(input.Text, "\r\n", "\n"))
	if !validText(input.Text) || input.Reply < 0 {
		return nil, invalid
	}
	ctx := r.Context()
	s.write.Lock()
	defer s.write.Unlock()
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var locked bool
	var limit int
	if err = tx.QueryRow(ctx, "SELECT locked,daily_limit FROM chat_room FOR SHARE").Scan(&locked, &limit); err != nil {
		return nil, err
	}
	if locked && !id.Admin {
		return nil, problem{403, "locked"}
	}
	gap := 2
	if id.NewUser {
		gap = 10
	}
	var muted, limited bool
	var used int
	err = tx.QueryRow(ctx, `INSERT INTO chat_users(uid,name) VALUES ($1,$2)
		ON CONFLICT(uid) DO UPDATE SET name=EXCLUDED.name
		RETURNING banned OR blocked OR coalesce(muted_until>now(),false),
		coalesce(last_sent > now()-make_interval(secs=>$3),false),
		coalesce(daily_limit,$4), `+usedToday, id.Subject, id.Name, gap, limit).Scan(&muted, &limited, &limit, &used)
	if err != nil {
		return nil, err
	}
	if muted {
		return nil, problem{403, "muted"}
	}
	if limit > 0 && used >= limit {
		return nil, problem{429, "daily_limit"}
	}
	if limited {
		return nil, problem{429, "slow"}
	}
	var msg message
	err = tx.QueryRow(ctx, `INSERT INTO chat_messages(uid,name,badge,body,reply)
		SELECT $1,$2,$3,$4,NULLIF($5::bigint,0)
		WHERE $5=0 OR EXISTS (SELECT 1 FROM chat_messages WHERE id=$5 AND `+recent+") RETURNING "+fields,
		id.Subject, id.Name, id.Badge, input.Text, input.Reply).Scan(&msg.ID, &msg.User, &msg.Name, &msg.Badge, &msg.Text, &msg.Sent, &msg.Reply)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, missing
	}
	if err != nil {
		return nil, err
	}
	if _, err = tx.Exec(ctx, "UPDATE chat_users SET last_sent=now(),daily_sent=$2 WHERE uid=$1", id.Subject, used+1); err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	out := result{"message": msg}
	s.publish(out)
	return out, nil
}
