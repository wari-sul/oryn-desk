package ai

import (
	"strings"

	"github.com/wari-sul/oryn-desk/internal/events"
)

// Deterministic phrase lists for host-configured hold topics across the
// languages covered by HasEscalationCoverage (en, es, fr, de). Accents and
// German eszett are folded before matching; a trailing * matches inflections.
var holdTopicPhrases = map[string][]string{
	events.HoldTopicEarlyLate: {
		// English
		"early check in", "early checkin", "earlier check in", "earlier checkin",
		"check in early", "checkin early", "check in earlier", "checkin earlier",
		"check in before", "checkin before", "arrive before check in", "arrive before checkin",
		"arrive early", "arriving early", "early arrival", "get in early", "getting in early",
		"late check out", "late checkout", "later check out", "later checkout",
		"check out late", "checkout late", "check out later", "checkout later",
		"check out after", "checkout after", "stay past check out", "stay past checkout",
		"stay late", "staying late", "stay longer", "late departure",
		"extend check out", "extend checkout", "extended check out", "extended checkout",
		"drop off bags", "drop bags", "drop off luggage", "drop luggage",
		"leave bags", "leave luggage", "store luggage", "luggage storage", "bag storage",
		// Spanish
		"entrada anticipada", "llegada anticipada", "check in anticipado", "checkin anticipado",
		"entrar antes", "llegar antes", "check in antes", "checkin antes",
		"entrar mas temprano", "llegar mas temprano", "check in temprano", "checkin temprano",
		"salida tardia", "check out tardio", "checkout tardio",
		"salir mas tarde", "salir despues", "quedarme mas tarde", "quedarnos mas tarde",
		"check out mas tarde", "checkout mas tarde", "ampliar salida", "ampliar la salida",
		"extender salida", "extender la salida", "extender check out", "extender checkout",
		"dejar maletas", "dejar las maletas", "dejar nuestras maletas", "dejar equipaje", "dejar el equipaje", "dejar nuestro equipaje",
		"guardar maletas", "guardar las maletas", "guardar nuestras maletas", "guardar equipaje", "guardar el equipaje", "guardar nuestro equipaje",
		// French
		"arrivee anticipee", "check in anticipe", "checkin anticipe",
		"arriver plus tot", "entrer plus tot", "check in plus tot", "checkin plus tot",
		"arriver avant", "entrer avant",
		"depart tardif", "check out tardif", "checkout tardif",
		"partir plus tard", "rester plus tard", "quitter plus tard",
		"check out plus tard", "checkout plus tard",
		"prolonger depart", "prolonger le depart", "prolonger check out", "prolonger checkout",
		"deposer bagages", "deposer les bagages", "deposer mes bagages", "deposer nos bagages",
		"deposer valises", "deposer les valises", "deposer mes valises", "deposer nos valises",
		"laisser bagages", "laisser les bagages", "laisser mes bagages", "laisser nos bagages",
		"laisser valises", "laisser les valises", "laisser mes valises", "laisser nos valises",
		// German
		"fruher einchecken", "fruher check in", "fruher checkin",
		"fruherer check in", "fruherer checkin", "fruhe anreise", "fruhere anreise",
		"vorzeitig einchecken", "vorzeitig anreisen",
		"spater auschecken", "spater check out", "spater checkout",
		"spaterer check out", "spaterer checkout", "spate abreise", "spatere abreise",
		"langer bleiben", "checkout verlangern", "check out verlangern", "abreise verlangern",
		"gepack abstellen", "gepack lassen", "gepack unterstellen",
		"koffer abstellen", "koffer lassen", "koffer unterstellen",
	},
	events.HoldTopicPricingFees: {
		// English (refunds stay in hard escalation)
		"price*", "pricing", "fee", "fees", "discount*", "promo*", "coupon*",
		"cheaper", "total amount", "nightly rate", "weekly rate", "monthly rate",
		"daily rate", "special rate", "discounted rate", "rate per night",
		"cost", "costs", "how much is", "how much does", "how much for",
		"how much will", "how much would", "how much per",
		"extra charge*", "additional charge*", "deposit", "tax", "taxes",
		"invoice", "receipt", "quote", "waive",
		// Spanish
		"precio*", "tarifa*", "descuento*", "cupon*", "rebaja*",
		"mas barato", "mas barata", "cuanto cuesta", "cuanto sale",
		"cuanto es", "cuanto vale", "cuanto cobr*",
		"cargo adicional", "cargos adicionales", "cargo de limpieza", "costo de limpieza",
		"suplemento*", "tasa*", "impuesto*", "fianza", "deposito",
		"factura", "recibo", "presupuesto",
		// French
		"prix", "tarif*", "frais", "reduction*", "remise*", "rabais",
		"moins cher*", "combien coute*", "combien ca coute", "combien pour",
		"supplement*", "taxe*", "depot de garantie", "la caution", "une caution",
		"facture", "recu", "devis",
		// German
		"preis*", "gebuhr*", "kosten", "kostet", "rabatt*", "nachlass",
		"ermassig*", "gunstiger*", "billiger*",
		"wie viel kostet", "wieviel kostet", "was kostet",
		"zuschlag*", "aufpreis*", "kaution", "anzahlung",
		"steuer*", "kurtaxe", "ortstaxe", "rechnung", "quittung", "angebot",
		"endreinigung", "reinigungsgebuhr*",
	},
	events.HoldTopicPets: {
		// English
		"pet", "pets", "pet friendly", "dog", "dogs", "puppy", "puppies",
		"cat", "cats", "kitten*", "animal*", "service animal*",
		"emotional support", "furry friend*",
		// Spanish
		"mascota*", "perro*", "perrito*", "gato*", "gatito*",
		"acepta mascotas", "aceptan mascotas", "admiten mascotas",
		// French (avoid bare "chat" which collides with English "chat")
		"animaux", "chien*", "chiot*", "un chat", "mon chat", "notre chat",
		"avec chat", "avec un chat", "les chats", "des chats", "chaton*",
		"animal de compagnie", "animaux de compagnie",
		// German (avoid bare "tier" which collides with English "tier")
		"haustier*", "tiere", "ein tier", "mit tier", "hund", "hunde",
		"welpe*", "katze*", "katzchen", "tierfreundlich",
	},
	events.HoldTopicCancellation: {
		// English
		"cancel*", "call off", "not coming",
		"won't be able to make it", "wont be able to make it",
		"unable to make it", "can't make it", "cant make it", "cannot make it",
		"shorten stay", "shorten our stay", "shorten the stay",
		"reschedul*", "postpon*",
		// Spanish
		"anul*", "politica de cancelacion", "no podemos ir", "no podremos ir",
		"no puedo ir", "no podre ir", "no vamos a poder ir",
		"acortar estancia", "acortar la estancia", "posponer", "aplazar",
		// French
		"annul*", "politique d annulation", "conditions d annulation",
		"ne pouvons plus venir", "ne pourrons pas venir",
		"ne peux plus venir", "ne pourrai pas venir",
		"raccourcir sejour", "raccourcir le sejour", "reporter sejour", "reporter le sejour",
		// German
		"stornier*", "storno*", "rucktritt*", "absag*",
		"stornierungsbedingung*", "nicht anreisen", "nicht kommen",
		"aufenthalt verkurzen", "verschieben",
	},
}

// DetectHoldTopics returns every holdable topic detected in text, in the
// canonical order of events.HoldTopics.
func DetectHoldTopics(text string) []string {
	folded := strings.ReplaceAll(strings.ToLower(text), "ß", "ss")
	have := strings.Fields(normalizeForMatch(folded))
	if len(have) == 0 {
		return nil
	}
	var matched []string
	for _, topic := range events.HoldTopics {
		for _, phrase := range holdTopicPhrases[topic] {
			if matchesEscalationPhrase(have, phraseTokens(phrase)) {
				matched = append(matched, topic)
				break
			}
		}
	}
	return matched
}

// MatchHeldTopics returns the subset of topics detected in text that are
// active in held, in canonical order.
func MatchHeldTopics(text string, held []string) []string {
	if len(held) == 0 {
		return nil
	}
	active := make(map[string]bool, len(held))
	for _, h := range held {
		h = strings.ToLower(strings.TrimSpace(h))
		if events.IsHoldTopic(h) {
			active[h] = true
		}
	}
	if len(active) == 0 {
		return nil
	}
	var out []string
	for _, topic := range DetectHoldTopics(text) {
		if active[topic] {
			out = append(out, topic)
		}
	}
	return out
}

// MatchHeldTopic returns the first held topic detected in text and true, or
// ("", false) when none of the property's held topics match.
func MatchHeldTopic(text string, held []string) (string, bool) {
	matched := MatchHeldTopics(text, held)
	if len(matched) == 0 {
		return "", false
	}
	return matched[0], true
}

// HoldTopicLabel returns a human-readable label for a hold topic.
func HoldTopicLabel(topic string) string {
	switch topic {
	case events.HoldTopicEarlyLate:
		return "Early check-in / late checkout"
	case events.HoldTopicPricingFees:
		return "Pricing & fees"
	case events.HoldTopicPets:
		return "Pets"
	case events.HoldTopicCancellation:
		return "Cancellation"
	default:
		return topic
	}
}
