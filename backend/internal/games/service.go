// Package games manages drafts and schedule publication for a team.
package games

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LedLimon/quizzy/backend/internal/catalog"
	"github.com/LedLimon/quizzy/backend/internal/identity"
	"github.com/LedLimon/quizzy/backend/internal/roster"
	"github.com/LedLimon/quizzy/backend/internal/roster/queue"
	"github.com/LedLimon/quizzy/backend/internal/teams"
	"github.com/LedLimon/quizzy/backend/internal/telegram"
)

type Service struct {
	Pool       *pgxpool.Pool
	Access     teams.Access
	PinFormat  telegram.PinFormat
	MiniAppURL string
}

type actor struct {
	teamID, teamName, timeZone, memberID, userID string
	publicKey                                    string
	chatID, teamVersion                          int64
	canManageTeam                                bool
}

type gameTx struct {
	snapshot     bool     // read games and lineups without blocking roster writers
	readDefaults bool     // keep settings stable while creating a draft
	writeIDs     []string // games to lock before taking the team revision lock
	taskID       string   // lock the task's game before the team, then authorize the task
}

// Each attempt verifies Telegram membership outside the transaction, then
// checks the current chat, role and session after waiting for game locks.
func (s Service) withActor(ctx context.Context, teamID string, caller identity.Actor, action teams.Action,
	plan gameTx, run func(pgx.Tx, actor) error) error {
	return retryTransaction(func() error {
		return s.actorAttempt(ctx, teamID, caller, action, plan, run)
	})
}

func retryTransaction(attemptTx func() error) error {
	for attempt := 1; ; attempt++ {
		err := attemptTx()
		var dbErr *pgconn.PgError
		if attempt == 3 || !errors.As(err, &dbErr) || (dbErr.Code != "40P01" && dbErr.Code != "40001") {
			return err
		}
	}
}

func (s Service) actorAttempt(ctx context.Context, teamID string, caller identity.Actor, action teams.Action,
	plan gameTx, run func(pgx.Tx, actor) error) error {
	membership, err := s.Access.RequireAccess(ctx, teamID, caller.UserID, action)
	if err != nil {
		return err
	}
	var opts pgx.TxOptions
	if plan.snapshot {
		opts.IsoLevel = pgx.RepeatableRead
	}
	return pgx.BeginTxFunc(ctx, s.Pool, opts, func(tx pgx.Tx) error {
		a := actor{teamID: membership.TeamID, memberID: membership.MemberID, userID: caller.UserID}
		// Like Join/Leave, wait for the affected games first. Once we own
		// the team revision, no writer can commit a schedule change. Reading
		// other games must not wait on their locks while holding that revision.
		if len(plan.writeIDs) > 0 {
			if _, err := tx.Exec(ctx, `SELECT id FROM game WHERE team_id=$1 AND id=ANY($2::uuid[])
				ORDER BY id FOR UPDATE`, a.teamID, plan.writeIDs); err != nil {
				return err
			}
		}
		if plan.taskID != "" {
			if _, err := tx.Exec(ctx, `SELECT g.id FROM game g JOIN captain_task c
				ON c.team_id=g.team_id AND c.game_id=g.id
				WHERE c.team_id=$1 AND c.id=$2 FOR UPDATE OF g`, a.teamID, plan.taskID); err != nil {
				return err
			}
		}
		lock := " FOR NO KEY UPDATE OF t FOR SHARE OF m"
		if plan.snapshot {
			lock = " FOR SHARE OF m"
		} else if plan.readDefaults {
			lock = " FOR SHARE OF t, m"
		}
		err := tx.QueryRow(ctx, `
			SELECT t.name, t.time_zone, t.chat_id, t.public_key, t.version, m.role IN ('CAPTAIN', 'ADMIN')
			FROM team t JOIN team_member m ON m.team_id = t.id
			WHERE t.id = $1 AND t.status = 'ACTIVE' AND m.id = $2 AND m.user_id = $3 AND m.active`+lock,
			a.teamID, a.memberID, a.userID).Scan(&a.teamName, &a.timeZone, &a.chatID, &a.publicKey, &a.teamVersion, &a.canManageTeam)
		if errors.Is(err, pgx.ErrNoRows) {
			return teams.ErrNotFound
		}
		if err != nil {
			return err
		}
		if !membership.VerifiedForChat(a.chatID) {
			return teams.ErrNotFound
		}
		if err := caller.RequireActive(ctx, tx, s.Access.Now); err != nil {
			return err
		}
		if action == teams.ManageTeam && !a.canManageTeam {
			return teams.ErrRoleRequired
		}
		return run(tx, a)
	})
}

func (a actor) manages(d draft) bool {
	return a.canManageTeam || d.CaptainID != nil && *d.CaptainID == a.memberID
}

func (s Service) CreateDraft(ctx context.Context, teamID string, caller identity.Actor, cmd Command) (Detail, error) {
	var result Detail
	err := s.withActor(ctx, teamID, caller, teams.ManageTeam, gameTx{readDefaults: true}, func(tx pgx.Tx, a actor) error {
		var err error
		result, err = runCommand(ctx, tx, a, "createDraft", cmd, func(body []byte) (Detail, error) {
			return s.createDraft(ctx, tx, a, body)
		})
		return err
	})
	return result, err
}

func (s Service) createDraft(ctx context.Context, tx pgx.Tx, a actor, body []byte) (Detail, error) {
	var input struct {
		Fields         json.RawMessage `json:"fields"`
		JoinCreator    bool            `json:"joinCreator"`
		TemplateKey    *string         `json:"templateKey"`
		CatalogEventID *string         `json:"catalogEventId"`
		CatalogVersion *int64          `json:"catalogVersion"`
	}
	request, err := decodeObject(body, &input, "fields", "joinCreator")
	if err != nil {
		return Detail{}, err
	}
	for field := range request {
		switch field {
		case "fields", "joinCreator", "templateKey", "catalogEventId", "catalogVersion":
		default:
			return Detail{}, invalidField("", "Проверь поля запроса")
		}
	}
	if _, supplied := request["templateKey"]; supplied &&
		(input.TemplateKey == nil || strings.TrimSpace(*input.TemplateKey) == "") {
		return Detail{}, invalidField("templateKey", "Выбери шаблон команды")
	}
	if input.TemplateKey != nil && strings.ContainsRune(*input.TemplateKey, 0) {
		return Detail{}, invalidNULField("templateKey")
	}
	_, hasEvent := request["catalogEventId"]
	_, hasVersion := request["catalogVersion"]
	var event catalog.Selection
	manual := input.Fields
	if hasEvent || hasVersion {
		if input.CatalogEventID == nil || !validID(*input.CatalogEventID) ||
			input.CatalogVersion == nil || *input.CatalogVersion < 1 || *input.CatalogVersion > maxExactInteger {
			return Detail{}, invalidField("catalogEventId", "Укажи событие каталога и его версию")
		}
		event, err = catalog.Select(ctx, tx, a.teamID, *input.CatalogEventID, s.Access.Now())
		if errors.Is(err, pgx.ErrNoRows) {
			return Detail{}, teams.ErrNotFound
		}
		if err != nil {
			return Detail{}, err
		}
		if event.Version != *input.CatalogVersion {
			return Detail{}, ErrVersion
		}
		if event.Status != "ACTIVE" {
			reason := "Проверьте условия игры у организатора."
			if event.Status == "CANCELLED" {
				reason = "В афише указана отмена."
			} else if len(event.Warnings) > 0 {
				reason = strings.Join(event.Warnings, " ")
			}
			return Detail{}, &CatalogUnavailable{Reason: reason}
		}
		facts, err := event.Fields()
		if err != nil {
			return Detail{}, err
		}
		input.Fields, err = teams.EventFields(facts, manual)
		if err != nil {
			// A limit correction can be rejected during the merge, before draft validation.
			var edit struct {
				LimitCorrectionReason string `json:"limitCorrectionReason"`
			}
			if json.Unmarshal(manual, &edit) == nil && strings.ContainsRune(edit.LimitCorrectionReason, 0) {
				return Detail{}, invalidNULField("fields.limitCorrectionReason")
			}
			return Detail{}, invalidField("fields", "Проверь правки и причину изменения лимита организатора")
		}
		if input.TemplateKey == nil {
			input.TemplateKey = event.TemplateKey
		}
	}
	d, fallback, err := newDraft(ctx, tx, a, input.TemplateKey)
	if err != nil {
		return Detail{}, err
	}
	if hasEvent {
		d.CatalogEventID, d.City, d.TimeZone = &event.ID, &event.City, event.Zone
	}
	updates, err := d.apply(input.Fields, true)
	if err != nil {
		return Detail{}, err
	}
	if _, supplied := updates["bookingDeadlineAt"]; !supplied && fallback.DeadlineMinutesBeforeStart != nil {
		if *fallback.DeadlineMinutesBeforeStart < 1 || *fallback.DeadlineMinutesBeforeStart > int((1<<63-1)/time.Minute) {
			return Detail{}, invalidField("fields.bookingDeadlineAt", "Проверь срок подачи заявки в шаблоне")
		}
		deadline := d.StartsAt.Add(-time.Duration(*fallback.DeadlineMinutesBeforeStart) * time.Minute)
		d.BookingDeadlineAt = &deadline
	}
	if err := d.validate(d.TimeZone); err != nil {
		return Detail{}, err
	}
	_, assigned := updates["captainId"]
	if err := d.loadCaptain(ctx, tx, assigned); err != nil {
		return Detail{}, err
	}
	if d.Captain == nil {
		d.CaptainID = &a.memberID
		if err := d.loadCaptain(ctx, tx, true); err != nil {
			return Detail{}, err
		}
	}
	if input.JoinCreator {
		d.JoinCreatorID = &a.memberID
	}
	now := s.Access.Now()
	if err := d.insert(ctx, tx, now); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Detail{}, ErrState
		}
		return Detail{}, err
	}
	if d.BookingStatus == "CONFIRMED" {
		if err := d.saveDraftBooking(ctx, tx, a, now); err != nil {
			return Detail{}, err
		}
	}
	if hasEvent {
		if _, err := tx.Exec(ctx, `INSERT INTO game_source_snapshot(game_id,original_version,accepted_version,accepted_data,overrides)
		VALUES($1,$2,$2,$3,$4)`, d.ID, event.Version, event.Data, manual); err != nil {
			return Detail{}, err
		}
	}
	if err := audit(ctx, tx, a, d, "GAME_DRAFT_CREATED", map[string]any{"version": d.Version}); err != nil {
		return Detail{}, err
	}
	return d.managedDetail(ctx, tx, a, now)
}

func (s Service) GetManagedGame(ctx context.Context, teamID, gameID string, caller identity.Actor) (Detail, error) {
	var result Detail
	err := s.withActor(ctx, teamID, caller, teams.Participate, gameTx{snapshot: true}, func(tx pgx.Tx, a actor) error {
		d, err := readDraft(ctx, tx, a.teamID, gameID)
		if err != nil {
			return err
		}
		if !a.manages(d) || (d.Status != "DRAFT" && d.Status != "PUBLISHED") {
			return teams.ErrNotFound
		}
		if err := d.loadCaptain(ctx, tx, false); err != nil {
			return err
		}
		result, err = d.managedDetail(ctx, tx, a, s.Access.Now())
		return err
	})
	return result, err
}

func (s Service) ListManagedGames(ctx context.Context, teamID string, caller identity.Actor, from, to *time.Time) ([]Game, error) {
	var result []Game
	err := s.withActor(ctx, teamID, caller, teams.ManageTeam, gameTx{snapshot: true}, func(tx pgx.Tx, a actor) error {
		if from != nil && to != nil && !to.After(*from) {
			return invalidField("to", "Верхняя граница должна быть позже нижней")
		}
		var err error
		result, err = listManagedGames(ctx, tx, a, from, to, s.Access.Now())
		return err
	})
	return result, err
}

func (s Service) EditGame(ctx context.Context, teamID, gameID string, caller identity.Actor, cmd Command) (Detail, error) {
	if !validID(gameID) {
		return Detail{}, teams.ErrNotFound
	}
	var result Detail
	plan := gameTx{writeIDs: []string{gameID}}
	err := s.withActor(ctx, teamID, caller, teams.Participate, plan, func(tx pgx.Tx, a actor) error {
		d, err := readDraft(ctx, tx, a.teamID, gameID)
		if err != nil {
			return err
		}
		if !a.manages(d) {
			return teams.ErrNotFound
		}
		result, err = runCommand(ctx, tx, a, "editGame", cmd, func(body []byte) (Detail, error) {
			return s.editGame(ctx, tx, a, d, body)
		})
		return err
	})
	return result, err
}

func (s Service) editGame(ctx context.Context, tx pgx.Tx, a actor, d draft, body []byte) (Detail, error) {
	var input struct {
		Version           int64           `json:"expectedVersion"`
		ConfirmedStartsAt *time.Time      `json:"confirmedStartsAt"`
		ClearCreator      bool            `json:"clearInactiveCreator"`
		Fields            json.RawMessage `json:"fields"`
	}
	request, err := decodeObject(body, &input, "expectedVersion", "fields")
	if err != nil {
		return Detail{}, err
	}
	published := d.Status == "PUBLISHED"
	now := s.Access.Now()
	_, clearing := request["clearInactiveCreator"]
	switch {
	case clearing && d.Status != "DRAFT":
		return Detail{}, ErrState
	case published:
		if d.Frozen || !d.StartsAt.After(now) {
			return Detail{}, ErrState
		}
		if !exactFields(request, "expectedVersion", "fields", "confirmedStartsAt") || input.ConfirmedStartsAt == nil {
			return Detail{}, invalidField("confirmedStartsAt", "Подтверди дату и время опубликованной игры")
		}
		if !d.StartsAt.Equal(*input.ConfirmedStartsAt) {
			return Detail{}, ErrVersion
		}
	case d.Status != "DRAFT":
		return Detail{}, ErrState
	case clearing:
		if !input.ClearCreator || !exactFields(request, "expectedVersion", "fields", "clearInactiveCreator") {
			return Detail{}, invalidField("clearInactiveCreator", "Подтверди снятие автозаписи автора")
		}
	case !exactFields(request, "expectedVersion", "fields"):
		return Detail{}, invalidField("", "Проверь поля запроса")
	}
	if input.Version < 1 || input.Version > maxExactInteger {
		return Detail{}, invalidField("expectedVersion", "Укажи прочитанную версию игры")
	}
	if d.Version != input.Version {
		return Detail{}, ErrVersion
	}
	if clearing {
		// Hold the inactive membership through commit. A return that won the
		// lock first makes this correction inapplicable even at the same version.
		var active bool
		err := tx.QueryRow(ctx, `SELECT m.active FROM game g JOIN team_member m
			ON m.team_id=g.team_id AND m.id=g.join_creator_id
			WHERE g.team_id=$1 AND g.id=$2 FOR SHARE OF m`, a.teamID, d.ID).Scan(&active)
		if errors.Is(err, pgx.ErrNoRows) || active {
			return Detail{}, ErrState
		}
		if err != nil {
			return Detail{}, err
		}
		d.clearInactiveCreator = true
	}
	return s.applyEdit(ctx, tx, a, d, input.Fields, 0)
}

// Both callers have checked the game version and original kickoff. A
// nonzero source revision identifies the captain's accepted catalog patch.
func (s Service) applyEdit(ctx context.Context, tx pgx.Tx, a actor, d draft, fields json.RawMessage, sourceVersion int64) (Detail, error) {
	published := d.Status == "PUBLISHED"
	now := s.Access.Now()
	beforeVersion, beforeStart := d.Version, d.StartsAt
	previousMinimum := d.MinToBook
	// Unmarshalling a PATCH can overwrite the integer behind the pointer.
	var previousLimit int
	if d.OrganizerLimit != nil {
		previousLimit = *d.OrganizerLimit
	}
	before := fieldValues(d.draftFields)
	updates, err := d.apply(fields, false)
	if err != nil {
		return Detail{}, err
	}
	if err := d.validate(d.TimeZone); err != nil {
		return Detail{}, err
	}
	correctedLimit := sourceVersion == 0 && previousLimit > 0 && (d.OrganizerLimit == nil || *d.OrganizerLimit > previousLimit ||
		d.CatalogEventID != nil && *d.OrganizerLimit != previousLimit)
	if correctedLimit && !present(updates["limitCorrectionReason"]) {
		return Detail{}, invalidField("fields.limitCorrectionReason", "Объясни изменение лимита организатора")
	}
	if published {
		if err := ValidateForPublication(d.Conditions, d.TimeZone, now); err != nil {
			return Detail{}, err
		}
	}
	_, assigned := updates["captainId"]
	if err := d.loadCaptain(ctx, tx, assigned); err != nil {
		return Detail{}, err
	}
	after := fieldValues(d.draftFields)
	changed := make([]string, 0, len(after))
	for field, value := range after {
		if !bytes.Equal(before[field], value) {
			changed = append(changed, field)
		}
	}
	if len(changed) == 0 && !d.clearInactiveCreator {
		return d.managedDetail(ctx, tx, a, now)
	}
	if len(changed) > 0 && sourceVersion == 0 && d.CatalogEventID != nil {
		overrides := make(map[string]json.RawMessage, len(changed))
		for _, field := range changed {
			overrides[field] = after[field]
		}
		if _, err := tx.Exec(ctx, `UPDATE game_source_snapshot SET overrides=overrides||$2::jsonb WHERE game_id=$1`, d.ID, overrides); err != nil {
			return Detail{}, err
		}
	}
	if d.clearInactiveCreator {
		changed = append(changed, "joinCreator")
	}
	slices.Sort(changed)
	timingChanged, notice := notificationChanges(changed, before, after)
	var assignedAt *time.Time
	if slices.Contains(changed, "captainId") {
		assignedAt = new(s.Access.Now())
	}
	if err := d.update(ctx, tx, timingChanged, assignedAt); err != nil {
		return Detail{}, err
	}
	if slices.Contains(changed, "bookingStatus") || slices.Contains(changed, "confirmedSeats") {
		if err := d.saveDraftBooking(ctx, tx, a, now); err != nil {
			return Detail{}, err
		}
	}
	if assignedAt != nil {
		if err := queue.AssignCaptainTasks(ctx, tx, d.TeamID, d.ID, *d.CaptainID); err != nil {
			return Detail{}, err
		}
	}
	action := "GAME_DRAFT_EDITED"
	changes := map[string]any{"previousVersion": beforeVersion, "version": d.Version, "fields": changed}
	if d.clearInactiveCreator {
		changes["joinCreator"] = false
	}
	if sourceVersion != 0 {
		changes["catalogVersion"] = sourceVersion
	}
	if assignedAt != nil {
		changes["previousCaptainId"], changes["captainId"] = d.storedCaptainID, d.CaptainID
	}
	if correctedLimit {
		changes["previousOrganizerLimit"] = previousLimit
		changes["organizerLimit"] = d.OrganizerLimit
		changes["limitCorrectionReason"] = d.LimitCorrectionReason
	}
	if published {
		action = "GAME_EDITED"
		changes["confirmedStartsAt"] = beforeStart.UTC()
		if slices.Contains(changed, "capacity") || slices.Contains(changed, "waitlistEnabled") || previousMinimum != d.MinToBook {
			if err := roster.ReconcileSettings(ctx, tx, a.teamID, d.ID, previousMinimum); err != nil {
				return Detail{}, err
			}
			// Promotions advance the roster version independently of the edit.
			if err := tx.QueryRow(ctx, "SELECT roster_version FROM game WHERE team_id=$1 AND id=$2", a.teamID, d.ID).Scan(&d.RosterVersion); err != nil {
				return Detail{}, err
			}
		}
		var publicationID *string
		if err := tx.QueryRow(ctx, "SELECT publication_id FROM game WHERE team_id=$1 AND id=$2",
			a.teamID, d.ID).Scan(&publicationID); err != nil {
			return Detail{}, err
		}
		if _, err := s.renderPublication(ctx, tx, a.teamID, publicationID); err != nil {
			return Detail{}, err
		}
		// Target membership and schedule locks may have outlasted the
		// original start. Roll back the edit and any promotions together.
		now = s.Access.Now()
		if !beforeStart.After(now) || !d.StartsAt.After(now) {
			return Detail{}, ErrState
		}
		if err := queueGameUpdate(ctx, tx, a, d.ID, "edit", d.ID+":"+strconv.FormatInt(d.Version, 10)); err != nil {
			return Detail{}, err
		}
		if timingChanged {
			bookingTimeChanged := !beforeStart.Equal(d.StartsAt) || slices.Contains(changed, "bookingDeadlineAt")
			if err := d.rescheduleNotifications(ctx, tx, now, bookingTimeChanged); err != nil {
				return Detail{}, err
			}
			if err := d.queueChanges(ctx, tx, notice, now); err != nil {
				return Detail{}, err
			}
		}
	}
	if err := audit(ctx, tx, a, d, action, changes); err != nil {
		return Detail{}, err
	}
	return d.managedDetail(ctx, tx, a, now)
}

// Compare the normalized values to determine which field names to audit.
func fieldValues(f draftFields) map[string]json.RawMessage {
	data, _ := json.Marshal(f)
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(data, &fields)
	// Clearing an optional icon must still participate in the edit comparison.
	if f.Icon == nil {
		fields["icon"] = json.RawMessage("null")
	}
	return fields
}

func audit(ctx context.Context, tx pgx.Tx, a actor, d draft, action string, changes map[string]any) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO audit_log(team_id, actor_id, action, entity_type, entity_id, changes)
		VALUES ($1, $2, $3, 'GAME', $4, $5)`, a.teamID, a.userID, action, d.ID, changes)
	return err
}
