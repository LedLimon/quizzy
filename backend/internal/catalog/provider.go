// Package catalog defines the common contract for public quiz schedules.
package catalog

import (
	"context"
	"errors"
	"time"
	_ "time/tzdata"
)

var (
	ErrInterval = errors.New("catalog: expected ordered local day boundaries")
	ErrSchedule = errors.New("catalog: unrecognized schedule")
)

type City struct {
	Name     string
	TimeZone string // IANA name, e.g. Europe/Moscow
}

// QuizProvider reads [fromInclusive, toExclusive) in the city's time zone.
// Return an error for a failed fetch or unrecognized schedule. Only a
// recognized empty schedule can yield a complete batch with no events.
// Partial results carry warnings and must never imply cancellation.
type QuizProvider interface {
	Code() string
	Fetch(ctx context.Context, city City, fromInclusive, toExclusive time.Time) (ImportBatch, error)
}

// NewBatch validates the request before any I/O. Adapters must recognize the
// schedule before returning the batch, even when it contains no events.
func NewBatch(provider string, city City, fromInclusive, toExclusive time.Time) (ImportBatch, error) {
	loc, err := time.LoadLocation(city.TimeZone)
	if err != nil || city.TimeZone == "" || city.TimeZone == "Local" {
		return ImportBatch{}, ErrInterval
	}
	from, to := fromInclusive.In(loc), toExclusive.In(loc)
	if !from.Before(to) || !midnight(from) || !midnight(to) {
		return ImportBatch{}, ErrInterval
	}
	return ImportBatch{
		Provider: provider, City: city, FromInclusive: from, ToExclusive: to,
		Complete: true,
	}, nil
}

func midnight(t time.Time) bool {
	return t.Hour() == 0 && t.Minute() == 0 && t.Second() == 0 && t.Nanosecond() == 0
}
