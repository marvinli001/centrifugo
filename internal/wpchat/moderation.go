package wpchat

import (
	"net/http"

	"github.com/centrifugal/centrifuge"
	"github.com/jackc/pgx/v5"
)

func (s *server) moderation(r *http.Request, id *identity) (result, error) {
	if !id.Admin {
		return nil, denied
	}
	ctx := r.Context()
	reports, err := s.messages(ctx, "id IN (SELECT message FROM chat_reports) ORDER BY id LIMIT 100")
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx, "SELECT uid,name,banned FROM chat_users WHERE banned OR muted_until>now() ORDER BY uid")
	if err != nil {
		return nil, err
	}
	type restriction struct {
		User   string `json:"user"`
		Name   string `json:"name"`
		Banned bool   `json:"banned"`
	}
	users, err := pgx.CollectRows(rows, pgx.RowToStructByPos[restriction])
	if err != nil {
		return nil, err
	}
	limit, overrides, err := s.limits(r)
	return result{"reports": reports, "users": users, "dailyLimit": limit, "overrides": overrides}, err
}

func (s *server) action(r *http.Request, id *identity) (result, error) {
	var input struct {
		Action string `json:"action"`
		ID     int64  `json:"id"`
		User   string `json:"user"`
	}
	if !decode(r, &input) {
		return nil, invalid
	}
	if !id.Admin && input.Action != "report" {
		return nil, denied
	}
	ctx := r.Context()
	s.write.Lock()
	defer s.write.Unlock()
	event := result{"sync": true}
	var query string
	var args []any
	switch input.Action {
	case "report":
		_, err := s.db.Exec(ctx, "INSERT INTO chat_reports SELECT id,$2 FROM chat_messages WHERE id=$1 AND "+recent+" ON CONFLICT DO NOTHING", input.ID, id.Subject)
		return nil, err
	case "dismiss":
		_, err := s.db.Exec(ctx, "DELETE FROM chat_reports WHERE message=$1", input.ID)
		return nil, err
	case "delete":
		query = "DELETE FROM chat_messages WHERE id=$1"
		args = []any{input.ID}
		event["removed"] = input.ID
	case "pin":
		query = "UPDATE chat_room SET pin=$1 WHERE EXISTS (SELECT 1 FROM chat_messages WHERE id=$1 AND " + recent + ")"
		args = []any{input.ID}
	case "unpin":
		query = "UPDATE chat_room SET pin=NULL"
	case "lock", "unlock":
		query = "UPDATE chat_room SET locked=$1"
		args = []any{input.Action == "lock"}
	case "mute", "ban", "restore":
		if input.User == id.Subject {
			return nil, invalid
		}
		query = `UPDATE chat_users SET banned=$2,
			muted_until=CASE WHEN $3 THEN now()+interval '10 minutes' ELSE NULL END WHERE uid=$1`
		args = []any{input.User, input.Action == "ban", input.Action == "mute"}
	default:
		return nil, invalid
	}
	tag, err := s.db.Exec(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, missing
	}
	if input.Action == "ban" {
		err = s.node.Disconnect(input.User, centrifuge.WithCustomDisconnect(centrifuge.DisconnectPermissionDenied))
	}
	s.publish(event)
	return nil, err
}

// Only signed server-to-server tokens may change the site's ban flag.
func (s *server) access(r *http.Request, id *identity) (result, error) {
	s.write.Lock()
	defer s.write.Unlock()
	_, err := s.db.Exec(r.Context(), `INSERT INTO chat_users(uid,blocked) VALUES($1,$2)
		ON CONFLICT(uid) DO UPDATE SET blocked=EXCLUDED.blocked`, id.Subject, id.Blocked)
	if err == nil && id.Blocked {
		err = s.node.Disconnect(id.Subject, centrifuge.WithCustomDisconnect(centrifuge.DisconnectPermissionDenied))
	}
	return nil, err
}
