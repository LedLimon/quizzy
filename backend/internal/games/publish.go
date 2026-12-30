package games

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/roster"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/telegram"
)

type InactiveCreator struct {
	GameID, Title string
}

func (e *InactiveCreator) Error() string {
	return fmt.Sprintf("Автор игры «%s» вышел из команды. Сними его автозапись и снова открой предпросмотр.", e.Title)
}

type Preview struct {
	Scope          string             `json:"scope,omitempty"`
	TeamID         string             `json:"teamId"`
	TeamName       string             `json:"teamName"`
	PreviewVersion string             `json:"previewVersion"`
	Games          []Game             `json:"games"`
	PinText        string             `json:"pinText"`
	PinCards       []telegram.PinCard `json:"pinCards,omitempty"`
	PinSize        *telegram.PinSize  `json:"pinSize,omitempty"`
	AsOf           *time.Time         `json:"asOf,omitempty"`
	Compact        bool               `json:"compact"`
	Warnings       []string           `json:"warnings"`
}

// The ID and delivery are absent only on pre-migration command replays.
type Publication struct {
	ID       string               `json:"publicationId,omitempty"`
	Delivery *PublicationDelivery `json:"delivery,omitempty"`
	TeamID   string               `json:"teamId"`
	GameIDs  []string             `json:"gameIds"`
	Pin      Pin                  `json:"pin"`
}

func scheduleCommand[T any](ctx context.Context, s Service, teamID string, caller identity.Actor, operation string, cmd Command,
	apply func(pgx.Tx, actor, []byte) (T, error), writeIDs ...string) (T, error) {
	var result T
	plan := gameTx{snapshot: operation == "previewSchedule", writeIDs: writeIDs}
	err := s.withActor(ctx, teamID, caller, teams.ManageTeam, plan, func(tx pgx.Tx, a actor) error {
		var err error
		result, err = runCommand(ctx, tx, a, operation, cmd, func(body []byte) (T, error) { return apply(tx, a, body) })
		return err
	})
	return result, err
}

func (s Service) Preview(ctx context.Context, teamID string, caller identity.Actor, cmd Command) (Preview, error) {
	return scheduleCommand(ctx, s, teamID, caller, "previewSchedule", cmd, func(tx pgx.Tx, a actor, body []byte) (Preview, error) {
		batch, err := parseBatch(body, false)
		if err != nil {
			return Preview{}, err
		}
		return s.prepareSchedule(ctx, tx, a, batch)
	})
}

func (s Service) Publish(ctx context.Context, teamID string, caller identity.Actor, cmd Command) (Publication, error) {
	batch, parseErr := parseBatch(cmd.Body, true)
	return scheduleCommand(ctx, s, teamID, caller, "publishSchedule", cmd, func(tx pgx.Tx, a actor, _ []byte) (Publication, error) {
		if parseErr != nil {
			return Publication{}, parseErr
		}
		preview, err := s.prepareSchedule(ctx, tx, a, batch)
		if err != nil {
			return Publication{}, err
		}
		var publicationID string
		var revision int64
		err = tx.QueryRow(ctx, `
			WITH target AS (
				UPDATE team SET schedule_revision=schedule_revision+1, updated_at=now()
				WHERE id=$1 RETURNING id, chat_id, schedule_revision
			)
			INSERT INTO publication(team_id, chat_id, revision, format)
			SELECT id, chat_id, schedule_revision, $2 FROM target RETURNING id, revision`,
			a.teamID, preview.PinSize.Format).Scan(&publicationID, &revision)
		if err != nil {
			return Publication{}, err
		}
		// Recheck kickoff after any wait for creator membership locks. The
		// row-count check rolls back the entire batch if a game has started.
		tag, err := tx.Exec(ctx, `
			WITH published AS (
				UPDATE game SET status = 'PUBLISHED', publication_id = $5, version = version + 1, updated_at = now()
				WHERE team_id = $1 AND id = ANY($2::uuid[]) AND status = 'DRAFT' AND starts_at > $4
				RETURNING team_id, id, version
			)
			INSERT INTO audit_log(team_id, actor_id, action, entity_type, entity_id, changes)
			SELECT team_id, $3, 'GAME_PUBLISHED', 'GAME', id, jsonb_build_object('version', version, 'publicationId', $5::uuid)
			FROM published`, a.teamID, batch.ids, a.userID, s.Access.Now(), publicationID)
		if err != nil {
			return Publication{}, err
		}
		if tag.RowsAffected() != int64(len(batch.ids)) {
			return Publication{}, ErrVersion
		}
		for _, id := range batch.ids {
			d, err := readDraft(ctx, tx, a.teamID, id)
			if err != nil {
				return Publication{}, err
			}
			now := s.Access.Now()
			if err := d.planNotifications(ctx, tx, now, d.dueBookingRule(now)); err != nil {
				return Publication{}, err
			}
		}
		return queuePublication(ctx, tx, a, publicationID, revision, "publish", cmd.Key)
	}, batch.ids...)
}

type draftBatch struct {
	ids      []string
	versions map[string]int64
	expected string
}

func parseBatch(body []byte, publish bool) (draftBatch, error) {
	var input struct {
		Drafts   []json.RawMessage `json:"drafts"`
		Expected string            `json:"expectedPreviewVersion"`
	}
	fields, err := decodeObject(body, &input, "drafts")
	if err != nil {
		return draftBatch{}, err
	}
	if publish && (!exactFields(fields, "drafts", "expectedPreviewVersion") || strings.TrimSpace(input.Expected) == "") {
		return draftBatch{}, invalidField("expectedPreviewVersion", "Передай версию предпросмотра")
	}
	if (!publish && !exactFields(fields, "drafts")) || len(input.Drafts) == 0 {
		return draftBatch{}, invalidField("drafts", "Выбери черновики для публикации")
	}
	batch := draftBatch{versions: make(map[string]int64), expected: input.Expected}
	for _, raw := range input.Drafts {
		var item struct {
			ID      string `json:"gameId"`
			Version int64  `json:"expectedVersion"`
		}
		fields, err := decodeObject(raw, &item, "gameId", "expectedVersion")
		if err != nil || !exactFields(fields, "gameId", "expectedVersion") || !validID(item.ID) || item.Version < 1 || item.Version > maxExactInteger {
			return draftBatch{}, invalidField("drafts", "Проверь идентификаторы и версии черновиков")
		}
		id := strings.ToLower(item.ID)
		if _, exists := batch.versions[id]; exists {
			return draftBatch{}, invalidField("drafts", "Укажи каждую игру один раз")
		}
		batch.ids = append(batch.ids, id)
		batch.versions[id] = item.Version
	}
	return batch, nil
}

type scheduledGame struct {
	draft
	preview         bool
	catalogVersion  int64
	creatorSeat     *roster.CreatorSeat
	inactiveCreator bool
}

func readSchedule(ctx context.Context, tx pgx.Tx, teamID string, ids []string, publicationID *string, now time.Time) ([]scheduledGame, error) {
	query := `SELECT ` + draftColumns + `, g.confirmed_seats, g.show_price,
			g.show_address, g.join_creator_id, captain.display_name, ` + inactiveCreator + `
		FROM game g ` + lockedCaptain + `
		WHERE g.team_id = $1 AND `
	args := []any{teamID, ids}
	if ids != nil {
		query += "g.id = ANY($2::uuid[])"
	} else {
		query += `g.publication_id IS NOT DISTINCT FROM $2::uuid AND g.status = 'PUBLISHED'
			AND coalesce(g.ends_at, g.starts_at + interval '3 hours') > $3`
		args = []any{teamID, publicationID, now}
	}
	rows, err := tx.Query(ctx, query+" ORDER BY g.id", args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (scheduledGame, error) {
		var g scheduledGame
		var name *string
		g.TeamID = teamID
		err := row.Scan(append(g.scanFields(), &g.ConfirmedSeats, &g.ShowPrice, &g.ShowAddress, &g.JoinCreatorID, &name, &g.inactiveCreator)...)
		if name != nil && g.CaptainID != nil {
			g.Captain = &Person{MemberID: *g.CaptainID, DisplayName: *name}
		}
		g.normalizeInstants()
		return g, err
	})
}

func (s Service) prepareSchedule(ctx context.Context, tx pgx.Tx, a actor, batch draftBatch) (Preview, error) {
	loc, err := time.LoadLocation(a.timeZone)
	if err != nil || a.timeZone == "" || a.timeZone == "Local" {
		return Preview{}, invalidField("timeZone", "Проверь часовой пояс команды")
	}
	now := s.Access.Now().In(loc)
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	end := start.AddDate(0, 0, 14)
	games, err := readSchedule(ctx, tx, a.teamID, batch.ids, nil, now)
	if err != nil {
		return Preview{}, err
	}
	if len(games) != len(batch.ids) {
		return Preview{}, teams.ErrNotFound
	}
	format := cmp.Or(s.PinFormat, telegram.PinRich)
	var warnings []string
	for i := range games {
		g := &games[i]
		if g.Status != "DRAFT" || g.Version != batch.versions[g.ID] {
			return Preview{}, ErrVersion
		}
		if g.inactiveCreator {
			return Preview{}, &InactiveCreator{GameID: g.ID, Title: g.Title}
		}
		if g.CatalogEventID == nil {
			continue
		}
		// Freeze the revision through publication. An edit between preview
		// and confirmation invalidates the digest even for a saved draft.
		var changed bool
		var status string
		err := tx.QueryRow(ctx, `SELECT c.version,c.version<>b.accepted_version,c.status FROM catalog_event c
			JOIN game_source_snapshot b ON b.game_id=$2 WHERE c.id=$1 FOR SHARE OF c`,
			*g.CatalogEventID, g.ID).Scan(&g.catalogVersion, &changed, &status)
		if err != nil {
			return Preview{}, err
		}
		if status == "CANCELLED" {
			warnings = append(warnings, fmt.Sprintf("В афише указана отмена игры «%s». Проверь её у организатора.", g.Title))
		} else if changed {
			warnings = append(warnings, fmt.Sprintf("Афиша игры «%s» изменилась. Проверь условия перед публикацией.", g.Title))
		}
	}
	version, err := scheduleVersion(a, start, format, games)
	if err != nil {
		return Preview{}, err
	}
	if batch.expected != "" {
		if batch.expected != version {
			return Preview{}, ErrVersion
		}
		// A digest alone does not prove that this captain saw a preview.
		var seen bool
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM command_result
			WHERE team_id = $1 AND user_id = $2 AND operation = 'previewSchedule'
			AND response->>'previewVersion' = $3)`, a.teamID, a.userID, version).Scan(&seen)
		if err != nil {
			return Preview{}, err
		}
		if !seen {
			return Preview{}, ErrVersion
		}
	}
	// Read the clock again after waiting for game/member locks.
	now = s.Access.Now().In(loc)
	if !now.Before(start.AddDate(0, 0, 1)) {
		return Preview{}, ErrVersion
	}
	for _, g := range games {
		if g.BookingStatus != "NOT_REQUESTED" && g.BookingStatus != "CONFIRMED" {
			return Preview{}, invalidField("drafts", "Проверь статус брони перед публикацией")
		}
		if err := g.validate(g.TimeZone); err != nil {
			return Preview{}, err
		}
		if err := ValidateForPublication(g.Conditions, g.TimeZone, now); err != nil {
			return Preview{}, err
		}
		if !g.StartsAt.Before(end) {
			return Preview{}, invalidField("fields.startsAt", "Выбери дату в ближайшие 14 дней, включая сегодня")
		}
		if g.Captain == nil {
			return Preview{}, invalidField("fields.captainId", "Укажи капитана игры")
		}
	}
	slices.SortFunc(games, func(x, y scheduledGame) int {
		return cmp.Or(x.StartsAt.Compare(y.StartsAt), strings.Compare(x.ID, y.ID))
	})
	for i := range games {
		g := &games[i]
		if g.JoinCreatorID == nil {
			continue
		}
		g.creatorSeat, err = roster.JoinCreator(ctx, tx, a.teamID, g.ID, batch.expected == "")
		switch {
		case errors.Is(err, teams.ErrNotFound):
			return Preview{}, &InactiveCreator{GameID: g.ID, Title: g.Title}
		case errors.Is(err, roster.ErrClosed), errors.Is(err, roster.ErrFull):
			return Preview{}, invalidField("drafts", "Не удалось записать создателя игры. Проверь состав и лимит")
		case err != nil:
			return Preview{}, err
		}
	}
	lineups, err := scheduleLineups(ctx, tx, a.teamID, games)
	if err != nil {
		return Preview{}, err
	}
	preview, err := renderSchedule(a, games, lineups, s.newSchedule(a, start), now, format, version)
	preview.Scope = "SELECTED_DRAFTS"
	preview.Warnings = append(preview.Warnings, warnings...)
	return preview, err
}

// The rows are read in UUID order. Only conditions go into this version.
// Roster and delivery changes must survive confirmation without another preview.
func scheduleVersion(a actor, start time.Time, format telegram.PinFormat, games []scheduledGame) (string, error) {
	digest := sha256.New()
	encode := json.NewEncoder(digest)
	if err := encode.Encode([]any{a.teamID, a.teamVersion, a.teamName, a.timeZone, a.chatID, a.publicKey, start, format}); err != nil {
		return "", err
	}
	for _, g := range games {
		if err := encode.Encode([]any{g.ID, g.Status, g.Version, g.TimeZone, g.draftFields,
			g.JoinCreatorID, g.Captain != nil, g.catalogVersion}); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func (g draft) end() time.Time {
	if g.EndsAt != nil {
		return *g.EndsAt
	}
	return g.StartsAt.Add(3 * time.Hour)
}

func overlaps(games []scheduledGame) []string {
	warnings := []string{}
	var latestEnd time.Time
	var title string
	for _, g := range games {
		if g.StartsAt.Before(latestEnd) {
			warnings = append(warnings, fmt.Sprintf("Игры «%s» и «%s» пересекаются по времени", title, g.Title))
		}
		end := g.end()
		if end.After(latestEnd) {
			latestEnd, title = end, g.Title
		}
	}
	return warnings
}
