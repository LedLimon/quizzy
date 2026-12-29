package teams

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/jackc/pgx/v5"
)

type Template struct {
	Key       string   `json:"key"`
	Version   int64    `json:"version"`
	Organizer string   `json:"organizer"`
	Series    string   `json:"series"`
	League    *string  `json:"league"`
	Favorite  bool     `json:"favorite"`
	CaptainID *string  `json:"captainId"`
	Defaults  Defaults `json:"defaults"`
}

type TemplateList struct {
	Items   []Template   `json:"items"`
	History []SeriesGame `json:"history,omitempty"`
	Venues  []Venue      `json:"venues,omitempty"`
}

func (m Manager) Templates(ctx context.Context, teamID string, includeHistory bool) (TemplateList, error) {
	var list TemplateList
	err := m.withTeam(ctx, teamID, ManageTeam, false, func(tx pgx.Tx, actor Membership) error {
		s, err := preferences(ctx, tx, actor.TeamID)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
			SELECT key, version, organizer, series, league, favorite, captain_id, defaults
			FROM quiz_template WHERE team_id = $1 ORDER BY organizer, series, key`, actor.TeamID)
		if err != nil {
			return err
		}
		list.Items, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Template, error) {
			var t Template
			var raw []byte
			if err := row.Scan(&t.Key, &t.Version, &t.Organizer, &t.Series, &t.League, &t.Favorite, &t.CaptainID, &raw); err != nil {
				return Template{}, err
			}
			// Older templates can contain a partial override. Decode into a fresh
			// copy so a pointer-valued override cannot affect the next series.
			t.Defaults = s.Defaults
			if n := s.Defaults.DeadlineMinutesBeforeStart; n != nil {
				t.Defaults.DeadlineMinutesBeforeStart = new(*n)
			}
			if local := s.Defaults.Reminders.LocalTime; local != nil {
				t.Defaults.Reminders.LocalTime = new(*local)
			}
			if err := json.Unmarshal(raw, &t.Defaults); err != nil {
				return Template{}, err
			}
			return t, nil
		})
		if err != nil || !includeHistory {
			return err
		}
		return list.loadHistory(ctx, tx, actor.TeamID)
	})
	return list, err
}

func (m Manager) SaveTemplate(ctx context.Context, teamID, key string, cmd Command) (Template, error) {
	return change(ctx, m, teamID, ManageTeam, "saveTemplate", cmd, func(tx pgx.Tx, actor Membership, version int64, input fields) (Template, error) {
		t := Template{Key: key, Version: version + 1}
		if !validText(key) || !input.take("organizer", &t.Organizer) || !validText(t.Organizer) ||
			!input.take("series", &t.Series) || !validText(t.Series) ||
			!input.nullable("league", &t.League) || t.League != nil && strings.ContainsRune(*t.League, 0) ||
			!input.take("favorite", &t.Favorite) || !input.nullable("captainId", &t.CaptainID) ||
			!input.defaults(&t.Defaults) || len(input) != 0 {
			return Template{}, ErrInvalid
		}
		teamID := actor.TeamID
		if t.CaptainID != nil {
			if !validID(*t.CaptainID) {
				return Template{}, ErrInvalid
			}
			err := tx.QueryRow(ctx, `
				SELECT id FROM team_member WHERE team_id = $1 AND id = $2 AND active FOR SHARE`,
				teamID, *t.CaptainID).Scan(t.CaptainID)
			if err != nil {
				return Template{}, lookupError(err)
			}
		}
		if version > 0 {
			tag, err := tx.Exec(ctx, `
				INSERT INTO quiz_template_history(team_id, key, version, snapshot, replaced_by)
				SELECT team_id, key, version, to_jsonb(q), $4 FROM quiz_template q
				WHERE team_id = $1 AND key = $2 AND version = $3`, teamID, key, version, m.UserID)
			if err != nil {
				return Template{}, err
			}
			if tag.RowsAffected() != 1 {
				return Template{}, ErrVersion
			}
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO quiz_template(team_id, key, organizer, series, league, favorite, captain_id, defaults, version)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			ON CONFLICT (team_id, key) DO UPDATE SET organizer = excluded.organizer, series = excluded.series,
				league = excluded.league, favorite = excluded.favorite, captain_id = excluded.captain_id,
				defaults = excluded.defaults, version = excluded.version, updated_at = now()
			WHERE quiz_template.version = excluded.version - 1`,
			teamID, key, t.Organizer, t.Series, t.League, t.Favorite, t.CaptainID, t.Defaults, t.Version)
		if err != nil {
			return Template{}, err
		}
		if tag.RowsAffected() != 1 {
			return Template{}, ErrVersion
		}
		return t, m.audit(ctx, tx, teamID, "TEMPLATE_SAVED", "quiz_template", teamID,
			map[string]any{"key": key, "version": t.Version})
	})
}
