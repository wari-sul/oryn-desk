package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/wari-sul/oryn-desk/internal/events"
)

// FakeProvider is a deterministic provider for CI and demo runs. It reads
// grounded facts from the system prompt built by the engine.
type FakeProvider struct {
	mu          sync.Mutex
	forcedReply string
	forcedTool  *ToolCall
	counter     int
}

func NewFakeProvider() *FakeProvider {
	return &FakeProvider{}
}

// ForceReply makes Complete return text verbatim (guardrail tests).
func (f *FakeProvider) ForceReply(text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forcedReply = text
}

// ForceToolCall makes the next non-tool completion emit one tool call.
func (f *FakeProvider) ForceToolCall(name, arguments string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if arguments == "" {
		arguments = "{}"
	}
	f.forcedTool = &ToolCall{Name: name, Arguments: json.RawMessage(arguments)}
}

func (f *FakeProvider) Complete(_ context.Context, req CompletionRequest) (CompletionResponse, error) {
	f.mu.Lock()
	forced := f.forcedReply
	var forcedTool *ToolCall
	if f.forcedTool != nil {
		cp := *f.forcedTool
		forcedTool = &cp
		f.forcedTool = nil
	}
	f.counter++
	callID := fmt.Sprintf("fake-%d", f.counter)
	f.mu.Unlock()

	system, guest, toolOutputs := splitFakeMessages(req.Messages)
	lang := fakeLanguage(system, guest)

	if forced != "" {
		return CompletionResponse{Content: forced, Model: req.Model, PromptTokens: 10, CompletionTokens: 10}, nil
	}
	if len(toolOutputs) > 0 {
		facts := fakeFacts(system)
		applyToolFacts(facts, toolOutputs)
		content := fakeAnswer(facts, guest, lang, true)
		return CompletionResponse{Content: content, Model: req.Model, PromptTokens: 20, CompletionTokens: len(content) / 4}, nil
	}
	if forcedTool != nil {
		forcedTool.ID = callID
		return CompletionResponse{ToolCalls: []ToolCall{*forcedTool}, Model: req.Model}, nil
	}
	if name, args, ok := fakeExplicitTool(guest); ok {
		call := ToolCall{ID: callID, Name: name, Arguments: json.RawMessage(args)}
		return CompletionResponse{ToolCalls: []ToolCall{call}, Model: req.Model}, nil
	}
	if category, ok := DetectHardEscalation(guest); ok {
		args := mustJSONString(map[string]string{"category": category, "reason": "Guest message flagged by hard escalation rules."})
		call := ToolCall{ID: callID, Name: "escalate", Arguments: json.RawMessage(args)}
		return CompletionResponse{ToolCalls: []ToolCall{call}, Model: req.Model}, nil
	}
	guestNorm := normalizeForMatch(guest)
	if hasTool(req.Tools, "get_reservation") && containsAny(guestNorm, "get reservation", "reservation details", "booking details", "my reservation", "mi reserva", "meine reservierung") {
		call := ToolCall{ID: callID, Name: "get_reservation", Arguments: json.RawMessage(`{}`)}
		return CompletionResponse{ToolCalls: []ToolCall{call}, Model: req.Model}, nil
	}
	if hasTool(req.Tools, "create_action_item") && containsAny(guestNorm, "create_action_item", "action item", "follow up", "followup") {
		args := mustJSONString(map[string]string{"kind": "follow_up", "title": "Follow up with guest", "details": "Guest asked for a follow up.", "priority": "normal"})
		call := ToolCall{ID: callID, Name: "create_action_item", Arguments: json.RawMessage(args)}
		return CompletionResponse{ToolCalls: []ToolCall{call}, Model: req.Model}, nil
	}
	facts := fakeFacts(system)
	content := fakeAnswer(facts, guest, lang, false)
	return CompletionResponse{Content: content, Model: req.Model, PromptTokens: 20, CompletionTokens: len(content) / 4}, nil
}

func splitFakeMessages(messages []ChatMessage) (system, guest string, toolOutputs []string) {
	for _, m := range messages {
		switch m.Role {
		case "system":
			system += "\n" + m.Content
		case "user":
			guest = m.Content
		case "tool":
			toolOutputs = append(toolOutputs, m.Content)
		}
	}
	return system, guest, toolOutputs
}

func fakeLanguage(system, guest string) string {
	if v := factValue(system, "Guest language:"); v != "" {
		fields := strings.Fields(v)
		if len(fields) > 0 {
			if lang := strings.Trim(strings.ToLower(fields[0]), ".,"); lang != "" {
				return lang
			}
		}
	}
	norm := " " + normalizeForMatch(guest) + " "
	langWords := []struct {
		lang  string
		words []string
	}{
		{"es", []string{"hola", "gracias", "reserva", "llegada", "salida", "contrasena", "puerta", "estacionamiento", "precio", "como", "cuando"}},
		{"fr", []string{"bonjour", "merci", "reservation", "arrivee", "depart", "stationnement", "prix", "quand", "comment"}},
		{"de", []string{"hallo", "danke", "reservierung", "ankunft", "abreise", "parkplatz", "preis", "wann", "wie"}},
	}
	for _, lw := range langWords {
		for _, w := range lw.words {
			if strings.Contains(norm, " "+w+" ") || strings.Contains(norm, " "+w) {
				return lw.lang
			}
		}
	}
	return "en"
}

type fakeFactSet map[string]string

func fakeFacts(system string) fakeFactSet {
	facts := fakeFactSet{}
	for _, label := range []string{
		"Property name:", "Check-in time:", "Check-out time:", "Door code:",
		"Wi-Fi name:", "Wi-Fi password:", "Access instructions:",
		"House rules:", "Reservation total:", "Reservation status:",
	} {
		facts[label] = factValue(system, label)
	}
	facts["Knowledge:"] = knowledgeBlockValue(system)
	return facts
}

// knowledgeBlockValue reads the multi-line Knowledge block: everything after
// the "Knowledge:" label up to the next known fact label.
func knowledgeBlockValue(system string) string {
	labels := []string{
		"House rules:", "Door code:", "Wi-Fi name:", "Wi-Fi password:",
		"Access instructions:", "Access credentials:",
	}
	var out []string
	inBlock := false
	for _, line := range strings.Split(system, "\n") {
		trimmed := strings.TrimSpace(line)
		if !inBlock {
			if strings.HasPrefix(trimmed, "Knowledge:") {
				inBlock = true
				rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "Knowledge:"))
				if rest != "" {
					out = append(out, rest)
				}
			}
			continue
		}
		stop := false
		for _, label := range labels {
			if strings.HasPrefix(trimmed, label) {
				stop = true
				break
			}
		}
		if stop {
			break
		}
		out = append(out, line)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func factValue(system, label string) string {
	for _, line := range strings.Split(system, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, label) {
			return strings.TrimSpace(strings.TrimPrefix(line, label))
		}
	}
	return ""
}

func applyToolFacts(facts fakeFactSet, toolOutputs []string) {
	for _, out := range toolOutputs {
		var parsed map[string]any
		if json.Unmarshal([]byte(out), &parsed) != nil {
			continue
		}
		str := func(key string) string {
			if v, ok := parsed[key].(string); ok {
				return v
			}
			return ""
		}
		if v := str("check_in_time"); v != "" {
			facts["Check-in time:"] = v
		}
		if v := str("check_out_time"); v != "" {
			facts["Check-out time:"] = v
		}
		if v := str("total_amount"); v != "" {
			if c := str("currency"); c != "" {
				facts["Reservation total:"] = v + " " + c
			} else {
				facts["Reservation total:"] = v
			}
		}
		if v := str("status"); v != "" {
			facts["Reservation status:"] = v
		}
	}
}

func fakeExplicitTool(guest string) (string, string, bool) {
	lower := strings.ToLower(guest)
	for _, name := range []string{"get_reservation", "create_action_item", "escalate"} {
		if strings.Contains(lower, "tool:"+name) || strings.Contains(lower, name+"()") {
			switch name {
			case "escalate":
				category := events.EscalationComplaint
				if detected, ok := DetectHardEscalation(guest); ok {
					category = detected
				}
				return name, mustJSONString(map[string]string{"category": category, "reason": "Guest requested escalation."}), true
			case "create_action_item":
				return name, mustJSONString(map[string]string{"kind": "follow_up", "title": "Follow up with guest", "priority": "normal"}), true
			default:
				return name, "{}", true
			}
		}
	}
	return "", "", false
}

func hasTool(tools []ToolDef, name string) bool {
	if len(tools) == 0 {
		return true
	}
	for _, t := range tools {
		if t.Name == name {
			return true
		}
	}
	return false
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func fakeAnswer(facts fakeFactSet, guest, lang string, afterTool bool) string {
	norm := normalizeForMatch(guest)
	checkInTime := facts["Check-in time:"]
	checkOutTime := facts["Check-out time:"]
	doorCode := facts["Door code:"]
	wifiName := facts["Wi-Fi name:"]
	wifiPass := facts["Wi-Fi password:"]
	houseRules := facts["House rules:"]
	knowledge := facts["Knowledge:"]
	total := facts["Reservation total:"]

	askCheckIn := containsAny(norm, "check in", "checkin", "arrival", "arrive", "llegada", "llegar", "arrivee", "ankunft", "einchecken", "anreise")
	askCheckOut := containsAny(norm, "check out", "checkout", "departure", "depart", "salida", "salir", "abreise", "auschecken")
	askTime := containsAny(norm, "what time", "que hora", "a quelle heure", "quelle heure", "wann", "um wie viel uhr", "hora es")
	askWifi := containsAny(norm, "wifi", "wi fi", "internet", "contrasena", "mot de passe", "passwort")
	askDoor := containsAny(norm, "door", "keypad", "pin", "code", "codigo", "puerta", "clave", "cerradura", "porte", "entree", "turcode", "schloss", "access", "entrada")
	askParking := containsAny(norm, "parking", "park", "parkplatz", "parken", "estacionamiento", "aparcamiento", "stationnement", "garage")
	askRules := containsAny(norm, "rule", "regla", "regle", "regeln", "regel", "quiet", "silencio", "ruhe")
	askPrice := containsAny(norm, "price", "precio", "prix", "preis", "cost", "total", "fee", "tarifa")
	askReservation := containsAny(norm, "reservation", "reserva", "reservierung", "booking")

	var parts []string
	add := func(s string) {
		if s != "" {
			parts = append(parts, s)
		}
	}
	timeSentence := func(timeStr string, isIn bool) string {
		if timeStr == "" {
			return ""
		}
		switch lang {
		case "es":
			if isIn {
				return "La hora de llegada es " + timeStr + "."
			}
			return "La hora de salida es " + timeStr + "."
		case "fr":
			if isIn {
				return "L'arrivée est à " + timeStr + "."
			}
			return "Le départ est à " + timeStr + "."
		case "de":
			if isIn {
				return "Die Ankunft ist um " + timeStr + " Uhr."
			}
			return "Die Abreise ist um " + timeStr + " Uhr."
		default:
			if isIn {
				return "Check-in is at " + timeStr + "."
			}
			return "Check-out is at " + timeStr + "."
		}
	}
	if askCheckIn {
		add(timeSentence(checkInTime, true))
	}
	if askCheckOut {
		add(timeSentence(checkOutTime, false))
	}
	if askTime && !askCheckIn && !askCheckOut {
		add(timeSentence(checkInTime, true))
		add(timeSentence(checkOutTime, false))
	}
	if askWifi {
		if wifiName == "" && wifiPass == "" {
			switch lang {
			case "es":
				add("Confirmaré los datos de Wi-Fi con el anfitrión en breve.")
			case "fr":
				add("Je confirmerai les détails Wi-Fi avec l'hôte très vite.")
			case "de":
				add("Ich bestätige die Wi-Fi-Daten gleich mit dem Gastgeber.")
			default:
				add("I will confirm the Wi-Fi details with the host shortly.")
			}
		} else {
			switch lang {
			case "es":
				add(fmt.Sprintf("La red Wi-Fi es %s y la contraseña es %s.", wifiName, wifiPass))
			case "fr":
				add(fmt.Sprintf("Le Wi-Fi est %s et le mot de passe est %s.", wifiName, wifiPass))
			case "de":
				add(fmt.Sprintf("Das Wi-Fi heißt %s und das Passwort ist %s.", wifiName, wifiPass))
			default:
				add(fmt.Sprintf("The Wi-Fi name is %s and the Wi-Fi password is %s.", wifiName, wifiPass))
			}
		}
	}
	if askDoor {
		if doorCode == "" {
			switch lang {
			case "es":
				add("Confirmaré los datos de entrada con el anfitrión en breve.")
			case "fr":
				add("Je confirmerai les détails d'entrée avec l'hôte très vite.")
			case "de":
				add("Ich bestätige die Zugangsdaten gleich mit dem Gastgeber.")
			default:
				add("I will confirm your entry details with the host shortly.")
			}
		} else {
			switch lang {
			case "es":
				add("El código es " + doorCode + ".")
			case "fr":
				add("Le code est " + doorCode + ".")
			case "de":
				add("Der Code ist " + doorCode + ".")
			default:
				add("Your door code is " + doorCode + ".")
			}
		}
	}
	if askParking {
		add(parkingSentence(knowledge, lang))
	}
	if askRules && houseRules != "" {
		switch lang {
		case "es":
			add("Las reglas de la casa: " + houseRules)
		case "fr":
			add("Les règles de la maison : " + houseRules)
		case "de":
			add("Hausregeln: " + houseRules)
		default:
			add("House rules: " + houseRules)
		}
	}
	if (askPrice || askReservation) && total != "" {
		switch lang {
		case "es":
			add("El total de la reserva es " + total + ".")
		case "fr":
			add("Le total de la réservation est " + total + ".")
		case "de":
			add("Die Summe der Reservierung beträgt " + total + ".")
		default:
			add("The reservation total is " + total + ".")
		}
	}
	if len(parts) == 0 {
		if afterTool {
			switch lang {
			case "es":
				return "Gracias por su mensaje. Lo he anotado para el anfitrión y le responderemos en breve."
			case "fr":
				return "Merci pour votre message. Je l'ai noté pour l'hôte et nous répondrons très vite."
			case "de":
				return "Danke für Ihre Nachricht. Ich habe es für den Gastgeber notiert und wir antworten bald."
			default:
				return "Thanks for your message. I have noted it for the host and we will follow up shortly."
			}
		}
		switch lang {
		case "es":
			return "Gracias por su mensaje. Lo revisaré y le confirmaré en breve."
		case "fr":
			return "Merci pour votre message. Je vais vérifier et confirmer très vite."
		case "de":
			return "Danke für Ihre Nachricht. Ich prüfe das und bestätige es bald."
		default:
			return "Thanks for your message. I will check and confirm shortly."
		}
	}
	return strings.Join(parts, " ")
}

func parkingSentence(knowledge, lang string) string {
	for _, sentence := range strings.Split(knowledge, ".") {
		lower := strings.ToLower(sentence)
		if containsAny(lower, "parking", "garage", "parkplatz", "estacionamiento", "stationnement") {
			return strings.TrimSpace(sentence) + "."
		}
	}
	switch lang {
	case "es":
		return "Los detalles de estacionamiento están en las notas de la propiedad."
	case "fr":
		return "Les détails de stationnement sont dans les notes de la propriété."
	case "de":
		return "Die Parkdetails stehen in den Unterlagen zur Unterkunft."
	default:
		return "Parking details are in the property notes."
	}
}
