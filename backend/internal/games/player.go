package games

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/teams"
)

type ScheduleFilter struct {
	Mine, Available, NotJoined bool
	TeamID                     string
	From, To                   *time.Time
	AfterStart                 *time.Time
	AfterID                    string
	Limit                      int
}

type PersonalGame struct {
	Game     Game      `json:"game"`
	Overlaps []Overlap `json:"overlaps"`
}

type Overlap struct {
	TeamID string `json:"teamId"`
	GameID string `json:"gameId"`
	Status string `json:"status"`
}

func (s Service) GetGame(ctx context.Context, teamID, gameID string, caller identity.Actor) (Detail, error) {
	var result Detail
	err := s.withActor(ctx, teamID, caller, teams.Participate, gameTx{snapshot: true}, func(tx pgx.Tx, a actor) error {
		d, err := readDraft(ctx, tx, a.teamID, gameID)
		if err != nil {
			return err
		}
		now := s.Access.Now()
		switch d.Status {
		case "DRAFT":
			if !a.manages(d) {
				return teams.ErrNotFound
			}
		case "PUBLISHED":
			if !(scheduledGame{draft: d}).end().After(now) && !a.manages(d) {
				return teams.ErrNotFound
			}
		default:
			return teams.ErrNotFound
		}
		if err := d.loadCaptain(ctx, tx, false); err != nil {
			return err
		}
		result, err = d.managedDetail(ctx, tx, a, now)
		if d.Frozen {
			closeRegistration(&result.Game)
		}
		return err
	})
	return result, err
}

func closeRegistration(g *Game) {
	g.Actions.CanJoin = false
	g.Actions.CanLeave = false
	g.Actions.WarnBeforeLeave = false
}

// PlayerGames reads one extra row to distinguish a full last page. Personal
// conflicts can come from teams and dates outside the requested page.
func (s Service) PlayerGames(ctx context.Context, caller identity.Actor, f ScheduleFilter) ([]PersonalGame, error) {
	var result []PersonalGame
	err := retryTransaction(func() error {
		var err error
		result, err = s.playerGamesAttempt(ctx, caller, f)
		return err
	})
	return result, err
}

func (s Service) playerGamesAttempt(ctx context.Context, caller identity.Actor, f ScheduleFilter) ([]PersonalGame, error) {
	var verified []teams.Membership
	if f.TeamID != "" && !f.Mine {
		m, err := s.Access.RequireAccess(ctx, f.TeamID, caller.UserID, teams.Participate)
		if err != nil {
			return nil, err
		}
		verified = []teams.Membership{m}
	} else {
		var err error
		verified, err = s.Access.ForUser(ctx, caller.UserID)
		if err != nil {
			return nil, err
		}
	}

	var result []PersonalGame
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		if err := caller.RequireActive(ctx, tx, s.Access.Now); err != nil {
			return err
		}
		actors, err := scheduleActors(ctx, tx, caller.UserID, verified)
		if err != nil {
			return err
		}
		if _, ok := actors[f.TeamID]; f.TeamID != "" && !ok {
			return teams.ErrNotFound
		}
		result, err = readPlayerGames(ctx, tx, actors, f, s.Access.Now())
		return err
	})
	return result, err
}

// Read roles in the same snapshot as games. A successful Telegram check
// cannot be reused for a different chat or membership after a migration.
func scheduleActors(ctx context.Context, tx pgx.Tx, userID string, verified []teams.Membership) (map[string]actor, error) {
	checked := make(map[string]teams.Membership, len(verified))
	for _, m := range verified {
		checked[m.TeamID] = m
	}
	rows, err := tx.Query(ctx, `SELECT t.id, t.name, t.chat_id, m.id, m.role IN ('CAPTAIN','ADMIN')
		FROM team_member m JOIN team t ON t.id=m.team_id
		WHERE m.user_id=$1 AND m.active AND t.status='ACTIVE'`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	actors := make(map[string]actor)
	for rows.Next() {
		var a actor
		if err := rows.Scan(&a.teamID, &a.teamName, &a.chatID, &a.memberID, &a.canManageTeam); err != nil {
			return nil, err
		}
		m, ok := checked[a.teamID]
		if ok && m.MemberID == a.memberID && m.VerifiedForChat(a.chatID) {
			actors[a.teamID] = a
		}
	}
	return actors, rows.Err()
}

func readPlayerGames(ctx context.Context, tx pgx.Tx, actors map[string]actor, f ScheduleFilter, now time.Time) ([]PersonalGame, error) {
	teamIDs, memberIDs := make([]string, 0, len(actors)), make([]string, 0, len(actors))
	for _, a := range actors {
		teamIDs = append(teamIDs, a.teamID)
		memberIDs = append(memberIDs, a.memberID)
	}
	rows, err := tx.Query(ctx, `
		WITH personal AS (
			SELECT r.team_id, r.game_id, r.status, g.starts_at,
				coalesce(g.ends_at, g.starts_at + interval '3 hours') AS finish
			FROM registration r JOIN game g ON g.id=r.game_id AND g.team_id=r.team_id
			WHERE r.member_id=ANY(@members::uuid[]) AND r.status IN ('MAIN','WAITLIST')
				AND g.status='PUBLISHED' AND coalesce(g.ends_at, g.starts_at + interval '3 hours') > @now
		)
		SELECT `+draftColumns+`, g.team_id, captain.display_name, g.confirmed_seats, g.roster_frozen_at IS NOT NULL,
			CASE WHEN @mine THEN coalesce((
				SELECT jsonb_agg(jsonb_build_object('teamId', p.team_id, 'gameId', p.game_id, 'status', p.status)
					ORDER BY p.starts_at, p.game_id)
				FROM personal p WHERE p.game_id<>g.id AND p.starts_at<own.finish AND own.starts_at<p.finish
			),'[]') END
		FROM game g LEFT JOIN personal own ON own.game_id=g.id
		LEFT JOIN team_member captain ON captain.team_id=g.team_id AND captain.id=g.captain_id AND current_captain(g, captain)
		WHERE g.team_id=ANY(@teams::uuid[]) AND g.status='PUBLISHED'
			AND coalesce(g.ends_at, g.starts_at + interval '3 hours') > @now
			AND (NOT @mine OR own.game_id IS NOT NULL) AND (NOT @notJoined OR own.game_id IS NULL)
			AND (NOT @available OR (g.starts_at > @now AND g.roster_frozen_at IS NULL AND g.booking_status<>'DECLINED'
				AND (SELECT count(*) FROM registration r WHERE r.game_id=g.id AND r.status='MAIN')
					< CASE WHEN g.booking_status='CONFIRMED' THEN least(g.capacity,g.confirmed_seats) ELSE g.capacity END))
			AND (@team::uuid IS NULL OR g.team_id=@team)
			AND (@from::timestamptz IS NULL OR g.starts_at >= @from)
			AND (@to::timestamptz IS NULL OR g.starts_at < @to)
			AND (@after::timestamptz IS NULL OR (g.starts_at,g.id) > (@after,@id::uuid))
		ORDER BY g.starts_at,g.id LIMIT @limit`, pgx.NamedArgs{
		"teams": teamIDs, "members": memberIDs, "now": now, "mine": f.Mine,
		"available": f.Available, "notJoined": f.NotJoined, "team": nullableID(f.TeamID),
		"from": f.From, "to": f.To, "after": f.AfterStart, "id": nullableID(f.AfterID), "limit": f.Limit + 1,
	})
	if err != nil {
		return nil, err
	}
	type entry struct {
		scheduledGame
		conflicts []Overlap
	}
	entries, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (entry, error) {
		var e entry
		var name *string
		if err := row.Scan(append(e.scanFields(), &e.TeamID, &name, &e.confirmedSeats, &e.Frozen, &e.conflicts)...); err != nil {
			return entry{}, err
		}
		if name != nil {
			e.Captain = &Person{MemberID: *e.CaptainID, DisplayName: *name}
		}
		e.normalizeInstants()
		return e, nil
	})
	if err != nil {
		return nil, err
	}

	byTeam := make(map[string][]scheduledGame)
	for _, e := range entries {
		byTeam[e.TeamID] = append(byTeam[e.TeamID], e.scheduledGame)
	}
	lineups := make(map[string]map[string]Lineup)
	for team, batch := range byTeam {
		lineups[team], err = scheduleLineups(ctx, tx, team, batch)
		if err != nil {
			return nil, err
		}
	}
	items := make([]PersonalGame, len(entries))
	for i, e := range entries {
		game, _ := e.scheduleEntry(actors[e.TeamID], lineups[e.TeamID][e.ID], now)
		if e.Frozen {
			closeRegistration(&game)
		}
		items[i] = PersonalGame{Game: game, Overlaps: e.conflicts}
	}
	return items, nil
}

func nullableID(id string) *string {
	if id == "" {
		return nil
	}
	return &id
}
