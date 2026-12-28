package games

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"

	"github.com/jackc/pgx/v5"

	"github.com/LedLimon/quizzy/backend/internal/identity"
)

type Command struct {
	Key, Target string
	Body        []byte
}

// The claim, mutation, audit and saved response share one transaction. A
// concurrent duplicate waits for the first claim to commit or roll back.
func runCommand(ctx context.Context, tx pgx.Tx, a actor, operation string, cmd Command,
	apply func([]byte) (Detail, error)) (Detail, error) {
	if !validID(cmd.Key) || !json.Valid(cmd.Body) {
		return Detail{}, invalidField("", "Проверь ключ запроса и содержимое JSON")
	}
	decoder := json.NewDecoder(bytes.NewReader(cmd.Body))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return Detail{}, err
	}
	body, err := json.Marshal(value)
	if err != nil {
		return Detail{}, err
	}
	fingerprint := sha256.Sum256(append([]byte(cmd.Target+"\x00"), body...))
	tag, err := tx.Exec(ctx, `
		INSERT INTO command_result(user_id, team_id, operation, key, fingerprint)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (user_id, team_id, operation, key) DO NOTHING`,
		a.userID, a.teamID, operation, cmd.Key, fingerprint[:])
	if err != nil {
		return Detail{}, err
	}
	if tag.RowsAffected() == 0 {
		var same bool
		var result Detail
		err := tx.QueryRow(ctx, `
			SELECT fingerprint = $5, response FROM command_result
			WHERE user_id = $1 AND team_id = $2 AND operation = $3 AND key = $4`,
			a.userID, a.teamID, operation, cmd.Key, fingerprint[:]).Scan(&same, &result)
		if err != nil {
			return Detail{}, err
		}
		if !same {
			return Detail{}, identity.ErrConflict
		}
		return result, nil
	}
	result, err := apply(body)
	if err != nil {
		return Detail{}, err
	}
	_, err = tx.Exec(ctx, `
		UPDATE command_result SET response = $5
		WHERE user_id = $1 AND team_id = $2 AND operation = $3 AND key = $4`,
		a.userID, a.teamID, operation, cmd.Key, result)
	return result, err
}
