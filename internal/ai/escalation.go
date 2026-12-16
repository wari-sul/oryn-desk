package ai

import (
	"strings"
	"unicode"

	"github.com/wari-sul/oryn-desk/internal/events"
)

// Hard escalation phrases per frozen category. Accents are folded before
// matching, so "inundacion" matches "inundación". A trailing * matches
// inflections: "leak*" covers leak, leaks, leaking, and leaked.
var escalationPhrases = map[string][]string{
	events.EscalationSafety: {
		"smoke", "fire", "gas leak*", "gas smell*", "smell* gas", "carbon monoxide",
		"boiler leak*", "leaking boiler",
		"emergenc*", "break in", "broke in", "breaking in", "weapon", "gun",
		"injured", "injury", "ambulance", "911", "unsafe", "danger", "dangerous",
		"peligro", "peligroso", "incendio", "humo", "emergencia", "fuego",
		"herido", "arma", "ambulancia",
		"fuite de gaz", "odeur de gaz", "monoxyde", "incendie", "fumee",
		"urgence", "intoxication", "au secours", "blesse", "arme",
		// German (accents folded: umlauts become u/a/o). No bare "brand":
		// it is ordinary English ("brand new"). "brennt" is German-only.
		"rauch", "feuer", "brennt", "brandgeruch*", "brandalarm",
		"gasleck*", "gasgeruch", "kohlenmonoxid",
		"notfall*", "notruf", "gefahr*", "lebensgefahr", "verletz*",
		"rettungswagen", "einbruch", "einbrecher*", "waffe",
	},
	events.EscalationAccessProblem: {
		"locked out", "locked outside", "lock broken", "broken lock", "lock jammed",
		"jammed lock", "code doesn't work", "code does not work", "code not work*",
		"code isn't working", "code is not working", "can't get in", "cant get in",
		"cannot get in", "key missing", "missing key", "lost key", "key lost",
		"keypad dead", "keypad broken", "door stuck", "door won't open",
		"door wont open", "door not opening", "no puedo entrar",
		"codigo no funciona", "lockout", "puerta bloqueada", "llave perdida",
		"cerradura rota", "cle perdue", "serrure cassee", "porte bloquee",
		"code ne fonctionne pas", "code ne marche pas", "bloque dehors",
		"enferme dehors",
		"ausgesperrt", "schloss kaputt", "schloss defekt",
		"code funktioniert nicht", "code geht nicht",
		"komme nicht rein", "nicht rein", "schlussel verloren",
		"schlussel fehlt", "tur klemmt", "tur geht nicht auf",
		"tur lasst sich nicht offnen", "zahlenkombination funktioniert nicht",
	},
	events.EscalationDamage: {
		"broken", "broke the", "shattered", "flood*", "leak*", "burst pipe",
		"pipe burst", "damage*", "destroy*", "stain*", "crack*", "water damage",
		"roto", "rompio", "fuga*", "inundacion*", "dano*", "danado",
		"fuite*", "inondation*", "casse*", "degat*",
		// No bare "fleck*": ordinary English "a fleck of paint".
		"kaputt*", "zerbrochen*", "zerstort*", "schaden*", "wasserschaden",
		"leck*", "rohrbruch", "uberflutung*", "riss*", "beschadig*",
	},
	events.EscalationRefund: {
		"refund*", "money back", "reimburse*", "chargeback", "disput*",
		"overcharg*", "compensation", "reembolso*", "devolucion*",
		"rembours*", "litige", "trop paye",
		"ruckerstattung*", "erstattung*", "kostenruckerstattung*", "geld zuruck",
	},
	events.EscalationComplaint: {
		"complain*", "terrible", "disgusting", "dirty", "mold*", "cockroach*",
		"bedbug*", "bed bug*", "unacceptable", "unhappy", "dissatisfied",
		"horrible", "awful", "rude", "insalubre", "queja*", "sucio", "sucia",
		"cucaracha*", "chinche*", "plainte*", "reclamation*", "moisi*",
		"cafard*", "punaise*", "pas propre", "malpropre",
		"beschwerde*", "schmutzig*", "schrecklich", "ekelhaft", "schimmel",
		"kakerlake*", "bettwanzen*", "inakzeptabel", "unzufrieden",
		"ungeziefer", "dreckig*",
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

// Connectors may sit between phrase words ("boiler is leaking" matches
// "boiler leak*"). Negations are deliberately not connectors.
var escalationConnectors = map[string]bool{
	"is": true, "are": true, "was": true, "were": true, "be": true,
	"been": true, "being": true, "has": true, "have": true, "had": true,
	"will": true, "would": true, "can": true, "could": true, "may": true,
	"might": true, "must": true, "of": true, "the": true, "a": true,
	"an": true, "my": true, "our": true, "your": true, "their": true,
	"his": true, "her": true, "its": true, "this": true, "that": true,
	"these": true, "those": true, "now": true, "still": true, "just": true,
	"also": true, "very": true, "really": true, "de": true, "du": true,
	"des": true, "d": true, "del": true, "la": true, "le": true, "les": true,
	"el": true, "un": true, "una": true,
	// German connectors.
	"der": true, "die": true, "das": true, "den": true, "dem": true,
	"ein": true, "eine": true, "einen": true, "einem": true,
	"einer": true, "und": true, "ist": true, "sind": true, "war": true,
	"waren": true, "wird": true, "werden": true, "wurde": true,
	"sein": true, "haben": true, "hat": true, "kann": true, "konnen": true,
	"muss": true, "mussen": true, "auch": true, "nur": true, "jetzt": true,
	"noch": true, "sehr": true, "wirklich": true, "im": true, "am": true,
	"vom": true, "zum": true, "zur": true,
}

// HasEscalationCoverage reports whether the hard-escalation phrase lists
// cover lang (primary subtag). Autopilot must stay off for languages
// without coverage: an emergency in an uncovered language could otherwise
// be auto-sent as a normal reply.
func HasEscalationCoverage(lang string) bool {
	switch primaryLanguageTag(lang) {
	case "en", "es", "fr", "de":
		return true
	default:
		return false
	}
}

func primaryLanguageTag(lang string) string {
	lang = strings.ToLower(strings.TrimSpace(lang))
	if i := strings.IndexAny(lang, "-_"); i >= 0 {
		lang = lang[:i]
	}
	return lang
}

const maxEscalationConnectors = 2

// DetectHardEscalation classifies text into a frozen hard-escalation
// category. Code-enforced: the engine escalates on this result alone.
func DetectHardEscalation(text string) (string, bool) {
	have := strings.Fields(normalizeForMatch(text))
	for _, category := range escalationPriority {
		for _, phrase := range escalationPhrases[category] {
			if matchesEscalationPhrase(have, phraseTokens(phrase)) {
				return category, true
			}
		}
	}
	return "", false
}

// phraseTokens normalizes a phrase while keeping the * inflection marker.
func phraseTokens(phrase string) []string {
	var out []string
	for _, field := range strings.Fields(phrase) {
		wildcard := strings.HasSuffix(field, "*")
		parts := strings.Fields(normalizeForMatch(strings.TrimSuffix(field, "*")))
		if len(parts) == 0 {
			continue
		}
		if wildcard {
			parts[len(parts)-1] += "*"
		}
		out = append(out, parts...)
	}
	return out
}

func matchesEscalationPhrase(have, want []string) bool {
	if len(want) == 0 {
		return false
	}
	for i := 0; i < len(have); i++ {
		if !escalationWordMatches(have[i], want[0]) {
			continue
		}
		j := i + 1
		matched := true
		for k := 1; k < len(want); k++ {
			skipped := 0
			for j < len(have) && !escalationWordMatches(have[j], want[k]) &&
				skipped < maxEscalationConnectors && escalationConnectors[have[j]] {
				j++
				skipped++
			}
			if j >= len(have) || !escalationWordMatches(have[j], want[k]) {
				matched = false
				break
			}
			j++
		}
		if matched {
			return true
		}
	}
	return false
}

func escalationWordMatches(token, want string) bool {
	if stem, wildcard := strings.CutSuffix(want, "*"); wildcard {
		return stem != "" && strings.HasPrefix(token, stem)
	}
	return token == want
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
