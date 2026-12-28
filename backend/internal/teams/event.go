package teams

import (
	"encoding/json"
	"maps"
)

// EventFields builds the GameFields layer applied on top of the team and
// series defaults by the draft service. Conditions must come from a verified
// catalog snapshot, never from a second object supplied by the HTTP caller.
// Unknown source facts leave template values in place. Explicit manual nulls
// clear nullable fields, and objects such as price are replaced as a whole.
func EventFields(conditions, manual json.RawMessage) (json.RawMessage, error) {
	var facts, edits fields
	if json.Unmarshal(conditions, &facts) != nil || facts == nil || json.Unmarshal(manual, &edits) != nil || edits == nil {
		return nil, ErrInvalid
	}
	for key, value := range facts {
		switch key {
		case "title", "organizer", "series", "league", "number", "season", "startsAt", "endsAt",
			"format", "venue", "address", "instructions", "price", "organizerLimit", "organizerUrl":
		default:
			// A source cannot assign captains or override local preferences.
			return nil, ErrInvalid
		}
		if string(value) == "null" || key == "format" && string(value) == `"UNKNOWN"` {
			delete(facts, key)
		}
	}
	if original, ok := facts["organizerLimit"]; ok {
		if replacement, ok := edits["organizerLimit"]; ok && string(replacement) != string(original) {
			var reason string
			if json.Unmarshal(edits["limitCorrectionReason"], &reason) != nil || !validText(reason) {
				return nil, ErrInvalid
			}
		}
	}
	maps.Copy(facts, edits)
	return json.Marshal(facts)
}
