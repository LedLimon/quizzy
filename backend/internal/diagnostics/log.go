// Package diagnostics only records server-generated identifiers, fixed operation
// and result codes and numeric measurements. Never pass a request or error text.
package diagnostics

import (
	"context"
	"errors"
	"io"
	"log"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// net/http and dependencies may write arbitrary error and panic text to the
// standard logger. Do not let slog's default bridge forward those bytes.
type redactedWriter struct{}

func (redactedWriter) Write(b []byte) (int, error) {
	slog.Error("failure", "requestId", uuid.NewString(), "operation", "stdlib", "code", "FAILED")
	return len(b), nil
}

func Configure(dst io.Writer) {
	slog.SetDefault(slog.New(slog.NewJSONHandler(dst, nil)))
	log.SetOutput(redactedWriter{})
}

type requestKey struct{}

func requestID(ctx context.Context) string {
	if id, ok := ctx.Value(requestKey{}).(string); ok {
		return id
	}
	return uuid.NewString()
}

// Failure keeps even driver diagnostics and transport URLs out of the log.
func Failure(id, operation string, err error) {
	cause := "internal"
	var dbErr *pgconn.PgError
	if errors.As(err, &dbErr) {
		cause = "postgres"
		switch dbErr.Code {
		case "40P01", "40001", "55P03", "57014", "23505", "23503", "23514":
			cause += "/" + dbErr.Code
		}
	} else if errors.Is(err, context.Canceled) {
		cause = "canceled"
	} else if errors.Is(err, context.DeadlineExceeded) {
		cause = "timeout"
	}
	if id == "" {
		id = uuid.NewString()
	}
	slog.Error("failure", "requestId", id, "operation", operation, "code", "FAILED", "cause", cause)
}

type response struct {
	http.ResponseWriter
	status int
}

func (w *response) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func HTTP(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := uuid.NewString()
		w.Header().Set("X-Request-ID", id)
		r = r.WithContext(context.WithValue(r.Context(), requestKey{}, id))
		out := &response{ResponseWriter: w, status: http.StatusOK}
		start := time.Now()
		mux.ServeHTTP(out, r)
		if r.Pattern == "GET /healthz" && out.status == http.StatusOK {
			return
		}
		// Pattern comes from ServeMux. Never log the raw URL, method or headers.
		route := r.Pattern
		if route == "" || strings.HasPrefix(route, "/") { // ServeMux can return a redirect path.
			route = "unmatched"
		}
		log := slog.With("requestId", id, "operation", "http", "route", route,
			"code", out.status, "durationMs", time.Since(start).Milliseconds())
		for _, key := range []string{"teamId", "gameId"} {
			if value, err := uuid.Parse(r.PathValue(key)); err == nil {
				log = log.With(key, value.String())
			}
		}
		log.Info("request")
	})
}

// LookupFailure is shared by HTTP, setup and callback membership checks.
// The chat ID is only a query parameter. A missing team still counts.
func LookupFailure(db *pgxpool.Pool) func(context.Context, int64) {
	return func(ctx context.Context, chatID int64) {
		ctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		defer cancel()
		var team string
		_ = db.QueryRow(ctx, "SELECT id FROM team WHERE chat_id=$1", chatID).Scan(&team)
		slog.Warn("metric", "requestId", requestID(ctx), "operation", "membership",
			"teamId", team, "code", "MEMBERSHIP_UNAVAILABLE", "errors", 1)
	}
}
