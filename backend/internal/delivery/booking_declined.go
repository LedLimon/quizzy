package delivery

import (
	"context"
	"fmt"
	"html"

	"github.com/jackc/pgx/v5"
)

// The game is locked by start. Check the exact refusal cycle without depending
// on an assignee, their private chat, or the result of the captain's delivery.
func (n *notification) renderDecline(ctx context.Context, tx pgx.Tx, j Job) error {
	var title, when, key string
	err := tx.QueryRow(ctx, `
		SELECT g.title, to_char(g.starts_at AT TIME ZONE g.time_zone,'DD.MM.YYYY HH24:MI'), t.public_key
		FROM game g JOIN team t ON t.id=g.team_id
		JOIN captain_task c ON c.team_id=g.team_id AND c.game_id=g.id
		WHERE g.team_id=$1 AND g.id=$2 AND c.id=$3 AND c.kind='BOOKING_DECLINED' AND c.status='OPEN'
		  AND g.booking_status='DECLINED' AND g.status='PUBLISHED' AND g.starts_at>$4
		  AND g.roster_frozen_at IS NULL AND g.archived_at IS NULL`,
		j.TeamID, j.GameID, n.eventID, n.now()).Scan(&title, &when, &key)
	if err != nil {
		return err
	}
	n.chatID = j.ChatID
	n.text = fmt.Sprintf("<b>%s</b> · %s\nПлощадка отказала в брони, запись приостановлена. Состав и резерв сохранены.\n<a href=\"%s\">Открыть расписание</a>",
		visible(title), when, html.EscapeString(n.appURL+"?startapp="+key))
	return nil
}
