package games

import "strings"

// Price keeps the original amounts in kopecks and the organizer's wording.
type Price struct {
	Unit          string  `json:"unit"`
	AmountKopecks *int64  `json:"amountKopecks"`
	Extra         *Extra  `json:"extra"`
	SourceText    *string `json:"sourceText"`
}

type Extra struct {
	Kind          string `json:"kind"`
	Unit          string `json:"unit"`
	AmountKopecks *int64 `json:"amountKopecks"`
	Description   string `json:"description"`
}

type Estimate struct {
	GamePerPersonKopecks    *int64 `json:"gamePerPersonKopecks"`
	MinimumPerPersonKopecks *int64 `json:"minimumPerPersonKopecks"`
}

const maxExactInteger = 1<<53 - 1

func (p Price) validate() error {
	if !validAmount(p.Unit, p.AmountKopecks) {
		return invalidField("fields.price.amountKopecks", "Укажи сумму в копейках для выбранного тарифа")
	}
	if p.Extra == nil {
		return nil
	}
	extra := p.Extra
	if extra.Kind != "MIN_ORDER" && extra.Kind != "DEPOSIT" && extra.Kind != "OTHER" {
		return invalidField("fields.price.extra.kind", "Выбери вид доплаты")
	}
	if extra.Unit != "UNKNOWN" && extra.Unit != "PER_TEAM" && extra.Unit != "PER_PERSON" {
		return invalidField("fields.price.extra.unit", "Укажи, за кого берут доплату")
	}
	if extra.AmountKopecks != nil && (*extra.AmountKopecks < 0 || *extra.AmountKopecks > maxExactInteger) {
		return invalidField("fields.price.extra.amountKopecks", "Укажи сумму в копейках для выбранной доплаты")
	}
	if strings.TrimSpace(extra.Description) == "" {
		return invalidField("fields.price.extra.description", "Добавь пояснение к доплате")
	}
	if extra.Kind == "MIN_ORDER" && extra.Unit != "UNKNOWN" && p.AmountKopecks != nil && extra.AmountKopecks != nil &&
		*p.AmountKopecks+*extra.AmountKopecks > maxExactInteger {
		return invalidField("fields.price.extra.amountKopecks", "Сумма слишком велика")
	}
	return nil
}

func validAmount(unit string, amount *int64) bool {
	switch unit {
	case "UNKNOWN":
		return amount == nil
	case "FREE":
		return amount != nil && *amount == 0
	case "PER_PERSON", "PER_TEAM":
		return amount != nil && *amount >= 0 && *amount <= maxExactInteger
	default:
		return false
	}
}

// EstimatePrice takes the count of MAIN registrations. Reserve places are
// excluded. Only a known minimum order contributes to the evening minimum.
func EstimatePrice(price Price, mainCount int) *Estimate {
	if mainCount <= 0 {
		return nil
	}
	game := perPerson(price.Unit, price.AmountKopecks, int64(mainCount))
	estimate := &Estimate{GamePerPersonKopecks: game}
	if game != nil && price.Extra != nil && price.Extra.Kind == "MIN_ORDER" {
		extra := perPerson(price.Extra.Unit, price.Extra.AmountKopecks, int64(mainCount))
		if extra != nil {
			total := *game + *extra
			estimate.MinimumPerPersonKopecks = &total
		}
	}
	return estimate
}

func perPerson(unit string, amount *int64, mainCount int64) *int64 {
	if !validAmount(unit, amount) || amount == nil {
		return nil
	}
	share := *amount
	if unit == "PER_TEAM" {
		// Round up to a kopeck so the estimate covers the full team charge.
		share = *amount / mainCount
		if *amount%mainCount != 0 {
			share++
		}
	}
	return &share
}
