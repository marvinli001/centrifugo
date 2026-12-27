package wpchat

import (
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"
)

const dayStart = "date_trunc('day', now(), 'Asia/Shanghai')"
const usedToday = "CASE WHEN last_sent >= " + dayStart + " THEN daily_sent ELSE 0 END"

type allowance struct {
	Limit   int `json:"limit"`
	Used    int `json:"used"`
	ResetIn int `json:"resetIn"`
}

func (s *server) setLimit(r *http.Request, id *identity) (result, error) {
	if !id.Admin {
		return nil, denied
	}
	var input struct {
		Scope string `json:"scope"`
		User  string `json:"user"`
		Limit *int   `json:"limit"`
	}
	if !decode(r, &input) {
		return nil, invalid
	}
	if input.Scope != "inherit" && (input.Limit == nil || *input.Limit < 0 || *input.Limit > 1000000) {
		return nil, invalid
	}
	ctx := r.Context()
	s.write.Lock()
	defer s.write.Unlock()
	if input.Scope == "room" && input.User == "" {
		if _, err := s.db.Exec(ctx, "UPDATE chat_room SET daily_limit=$1", *input.Limit); err != nil {
			return nil, err
		}
	} else {
		uid, err := strconv.ParseUint(input.User, 10, 64)
		if err != nil || uid == 0 || strconv.FormatUint(uid, 10) != input.User {
			return nil, invalid
		}
		switch input.Scope {
		case "user":
			_, err = s.db.Exec(ctx, `INSERT INTO chat_users(uid,daily_limit) VALUES($1,$2)
				ON CONFLICT(uid) DO UPDATE SET daily_limit=EXCLUDED.daily_limit`, input.User, *input.Limit)
		case "inherit":
			if input.Limit != nil {
				return nil, invalid
			}
			_, err = s.db.Exec(ctx, "UPDATE chat_users SET daily_limit=NULL WHERE uid=$1", input.User)
		default:
			return nil, invalid
		}
		if err != nil {
			return nil, err
		}
	}
	s.publish(result{"sync": true})
	return nil, nil
}

type override struct {
	User  string `json:"user"`
	Name  string `json:"name"`
	Limit int    `json:"limit"`
	Used  int    `json:"used"`
}

func (s *server) limits(r *http.Request) (int, []override, error) {
	ctx := r.Context()
	var limit int
	if err := s.db.QueryRow(ctx, "SELECT daily_limit FROM chat_room").Scan(&limit); err != nil {
		return 0, nil, err
	}
	rows, err := s.db.Query(ctx, "SELECT uid,name,daily_limit,"+usedToday+" FROM chat_users WHERE daily_limit IS NOT NULL ORDER BY uid")
	if err != nil {
		return 0, nil, err
	}
	users, err := pgx.CollectRows(rows, pgx.RowToStructByPos[override])
	return limit, users, err
}
