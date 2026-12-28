package providers

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/LedLimon/quizzy/backend/internal/catalog"
)

var club60Rubles = regexp.MustCompile(`^([0-9]{1,3}(?: [0-9]{3})+|[0-9]+)(?:[.,]([0-9]{1,2}))? *(?:₽|руб\.?) *(.*)$`)

func club60Prices(texts []string, warn func(string)) (catalog.Price, *catalog.Surcharge) {
	var evidence, surchargeEvidence []string
	var price catalog.Price
	var surcharge *catalog.Surcharge
	var badPrice, badSurcharge bool
	for _, text := range texts {
		if text == "" || slices.Contains(evidence, text) {
			continue
		}
		evidence = append(evidence, text)
		base, extra, hasExtra := strings.Cut(text, "+")
		unit, amount := club60Amount(strings.TrimSpace(base))
		if unit == "UNKNOWN" || amount == nil || price.AmountKopecks != nil &&
			(price.Unit != unit || *price.AmountKopecks != *amount) {
			badPrice = true
		} else {
			price.Unit, price.AmountKopecks = unit, amount
		}
		if !hasExtra {
			continue
		}
		extra = strings.TrimSpace(extra)
		if !slices.Contains(surchargeEvidence, extra) {
			surchargeEvidence = append(surchargeEvidence, extra)
		}
		term, ok := club60Extra(extra)
		badSurcharge = badSurcharge || !ok
		if surcharge == nil {
			surcharge = &term
			continue
		}
		if surcharge.Kind != term.Kind {
			surcharge.Kind = "OTHER"
			badSurcharge = true
		}
		if term.Unit != "UNKNOWN" {
			badSurcharge = badSurcharge || surcharge.Unit != "UNKNOWN" && surcharge.Unit != term.Unit
			surcharge.Unit = term.Unit
		}
		if term.AmountKopecks != nil {
			badSurcharge = badSurcharge || surcharge.AmountKopecks != nil && *surcharge.AmountKopecks != *term.AmountKopecks
			surcharge.AmountKopecks = term.AmountKopecks
		}
	}
	if badPrice || len(evidence) == 0 {
		price.Unit, price.AmountKopecks = "UNKNOWN", nil
		if badPrice {
			warn("расходятся или не распознаны условия основной оплаты")
		} else {
			warn("нет условий основной оплаты")
		}
	}
	price.SourceText = strings.Join(evidence, "\n")
	if surcharge != nil {
		surcharge.SourceText = strings.Join(surchargeEvidence, "\n")
		if badSurcharge {
			warn("расходятся или не распознаны условия доплаты")
			surcharge.Unit, surcharge.AmountKopecks = "UNKNOWN", nil
		}
	}
	return price, surcharge
}

func club60Extra(label string) (catalog.Surcharge, bool) {
	label = strings.ToLower(label)
	for _, extra := range []struct{ prefix, kind string }{
		{"депозит", "DEPOSIT"}, {"минимальный заказ", "MIN_ORDER"}, {"доплата", "OTHER"},
	} {
		amountText, found := strings.CutPrefix(label, extra.prefix)
		if !found || amountText != "" && !strings.ContainsAny(amountText[:1], " :") {
			continue
		}
		amountText = strings.TrimLeft(amountText, " :")
		unit, amount := club60Amount(amountText)
		return catalog.Surcharge{Kind: extra.kind, Price: catalog.Price{Unit: unit, AmountKopecks: amount}},
			amountText == "" || amount != nil && unit != "FREE"
	}
	return catalog.Surcharge{Kind: "OTHER", Price: catalog.Price{Unit: "UNKNOWN"}}, false
}

func club60Amount(label string) (string, *int64) {
	label = strings.ToLower(label)
	if label == "бесплатно" {
		zero := int64(0)
		return "FREE", &zero
	}
	parts := club60Rubles.FindStringSubmatch(label)
	if parts == nil {
		return "UNKNOWN", nil
	}
	rubles, err := strconv.ParseInt(strings.ReplaceAll(parts[1], " ", ""), 10, 64)
	fraction, _ := strconv.ParseInt(parts[2], 10, 64)
	if len(parts[2]) == 1 {
		fraction *= 10
	}
	if err != nil || rubles > (1<<53-1-fraction)/100 {
		return "UNKNOWN", nil
	}
	amount := rubles*100 + fraction
	switch parts[3] {
	case "с команды", "за команду":
		return "PER_TEAM", &amount
	case "с человека", "за человека", "с участника", "за участника":
		return "PER_PERSON", &amount
	case "":
		return "UNKNOWN", &amount
	}
	return "UNKNOWN", nil
}
