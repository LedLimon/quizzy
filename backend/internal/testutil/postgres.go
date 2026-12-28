package testutil

import (
	"testing"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

// Postgres starts an empty database owned by this test, independent of DATABASE_URL.
func Postgres(t testing.TB) string {
	t.Helper()
	ctx := t.Context()
	db, err := postgres.Run(ctx, "postgres:16.14-alpine", postgres.BasicWaitStrategies())
	testcontainers.CleanupContainer(t, db)
	if err != nil {
		t.Fatal(err)
	}
	dsn, err := db.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	return dsn
}
