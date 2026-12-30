package contracts

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"
)

// These are wire-format probes, independent of the backend and its storage types.
type resultFields struct {
	Score                   *float64 `json:"score"`
	Place                   *int     `json:"place"`
	TotalTeams              *int     `json:"totalTeams"`
	AttendedRegistrationIDs []string `json:"attendedRegistrationIds"`
}

type result struct {
	resultFields
	Version   int64     `json:"version"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type saveResult struct {
	resultFields
	ExpectedVersion int64 `json:"expectedVersion"`
}

type registrationChange struct {
	TeamID       string `json:"teamId"`
	GameID       string `json:"gameId"`
	Registration struct {
		RegistrationID string `json:"registrationId"`
		Status         string `json:"status"`
		Position       *int   `json:"position"`
	} `json:"registration"`
	Roster struct {
		MainCount      int  `json:"mainCount"`
		Capacity       int  `json:"capacity"`
		WaitingCount   int  `json:"waitingCount"`
		AvailableSeats int  `json:"availableSeats"`
		CanWaitlist    bool `json:"canWaitlist"`
	} `json:"roster"`
	BookingStatus string `json:"bookingStatus"`
	RosterVersion int64  `json:"rosterVersion"`
	Message       string `json:"message"`
}

func example(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("examples/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// Compare JSON values, preserving missing vs null, [] vs null and exact key spelling.
func checkJSON(t *testing.T, data []byte, value any) {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var want, got any
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(encoded, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("Go JSON %s differs from %s", encoded, data)
	}
}

func TestWireJSON(t *testing.T) {
	for name, value := range map[string]any{
		"last-seat":       new(registrationChange),
		"waitlist":        new(registrationChange),
		"late-waitlist":   new(registrationChange),
		"left":            new(registrationChange),
		"left-waitlist":   new(registrationChange),
		"offer-accepted":  new(registrationChange),
		"offer-declined":  new(registrationChange),
		"offer-passed":    new(registrationChange),
		"save-first":      new(saveResult),
		"save-edit":       new(saveResult),
		"place-only":      new(result),
		"teams-only":      new(result),
		"zero-score":      new(result),
		"zero-attendance": new(result),
		"result":          new(result),
	} {
		t.Run(name, func(t *testing.T) {
			data := example(t, name)
			if err := json.Unmarshal(data, value); err != nil {
				t.Fatal(err)
			}
			checkJSON(t, data, value)
		})
	}
}

func TestArchiveResult(t *testing.T) {
	for _, name := range []string{"no-result", "archived-game", "cancelled-game"} {
		t.Run(name, func(t *testing.T) {
			var card struct {
				Game struct {
					Result json.RawMessage `json:"result"`
				} `json:"game"`
			}
			if err := json.Unmarshal(example(t, name), &card); err != nil {
				t.Fatal(err)
			}
			var saved *result
			if name == "archived-game" {
				if err := json.Unmarshal(example(t, "result"), &saved); err != nil {
					t.Fatal(err)
				}
			}
			checkJSON(t, card.Game.Result, saved)
		})
	}
}
