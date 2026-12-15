package ai

import (
	"strings"
	"unicode"

	"github.com/wari-sul/oryn-desk/internal/events"
)

// Hard escalation phrases per frozen category. Accents are folded before
// matching, so "inundacion" matches "inundación".
var escalationPhrases = map[string][]string{
	events.EscalationSafety: {
		"smoke", "fire", "gas leak", "carbon monoxide", "emergency",
		"break in", "break-in", "weapon", "injured", "ambulance", "911",
		"unsafe", "peligro", "incendio", "humo", "emergencia",
	},
	events.EscalationAccessProblem: {
		"locked out", "lock broken", "code doesn't work", "code does not work",
		"code not working", "can't get in", "cant get in", "cannot get in",
		"key missing", "keypad dead", "no puedo entrar", "codigo no funciona",
		"lockout", "locked outside",
	},
	events.EscalationDamage: {
		"broken", "shattered", "flood", "leak", "flooding", "burst pipe",
		"damaged", "destroyed", "stain", "roto", "fuga", "inundacion",
		"dano", "water damage", "pipe burst",
	},
	events.EscalationRefund: {
		"refund", "money back", "reimburse", "chargeback", "dispute",
		"overcharged", "reembolso", "devolucion",
	},
	events.EscalationComplaint: {
		"complaint", "terrible", "disgusting", "dirty", "mold",
		"cockroach", "bedbug", "bed bug", "unacceptable", "manager",
		"queja", "sucio", "cucaracha",
	},
}

// Checked in this order when several categories match.
var escalationPriority = []string{
	events.EscalationSafety,
	events.EscalationAccessProblem,
	events.EscalationDamage,
	events.EscalationRefund,
	events.EscalationComplaint,
}

// DetectHardEscalation classifies text into a frozen hard-escalation
// category. Code-enforced: the engine escalates on this result alone.
func DetectHardEscalation(text string) (string, bool) {
	norm := " " + normalizeForMatch(text) + " "
	for _, category := range escalationPriority {
		for _, phrase := range escalationPhrases[category] {
			if strings.Contains(norm, " "+normalizeForMatch(phrase)+" ") ||
				strings.Contains(norm, normalizeForMatch(phrase)) && phrase == "911" {
				return category, true
			}
		}
	}
	return "", false
}

// normalizeForMatch lowercases, folds accents, and collapses punctuation
// to single spaces so "code doesn't work" matches its phrase form.
func normalizeForMatch(s string) string {
	var b strings.Builder
	lastSpace := true
	for _, r := range strings.ToLower(s) {
		r = foldAccent(r)
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			lastSpace = false
		} else if !lastSpace {
			b.WriteByte(' ')
			lastSpace = true
		}
	}
	return strings.TrimSpace(b.String())
}

func foldAccent(r rune) rune {
	switch r {
	case 'á', 'à', 'ä', 'â', 'ã':
		return 'a'
	case 'é', 'è', 'ë', 'ê':
		return 'e'
	case 'í', 'ì', 'ï', 'î':
		return 'i'
	case 'ó', 'ò', 'ö', 'ô', 'õ':
		return 'o'
	case 'ú', 'ù', 'ü', 'û':
		return 'u'
	case 'ñ':
		return 'n'
	case 'ç':
		return 'c'
	}
	return r
}
