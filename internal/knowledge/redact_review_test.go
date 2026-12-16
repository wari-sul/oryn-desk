package knowledge_test

import (
	"strings"
	"testing"

	"github.com/wari-sul/oryn-desk/internal/knowledge"
)

// PR36 review 4: redaction must fail closed on common phrasing: bare
// "code", "combination", "key box", and a code on the line after the label.
func TestRedactAccessSecretsFailClosed(t *testing.T) {
	// Deliberately not the codes in the text: only the fail-closed
	// keyword+code-like detection can catch these.
	secrets := []string{"9999"}
	mustDrop := []string{
		"The code for the front door is 4821.",
		"Key box combination 4821.",
		"Lockbox combination:\n4821",
		"The lockbox code is on the keypad: 4821.",
		"El código de la puerta es 4821.",
		"La combinación de la cerradura es 4821.",
		"Le code de la porte est 4821.",
		"La combinaison du boîtier est 4821.",
		"Die Zahlenkombination ist 4821.",
		"Der Code für die Haustür ist 4821.",
		"The Wi-Fi password is Sunrise2026.",
		"Use 4821 on the keypad.",
	}
	for _, text := range mustDrop {
		out := knowledge.RedactAccessSecrets(text, secrets)
		lower := strings.ToLower(out)
		for _, leaked := range []string{"4821", "sunrise2026"} {
			if strings.Contains(lower, leaked) {
				t.Errorf("RedactAccessSecrets(%q) = %q, still contains %q", text, out, leaked)
			}
		}
	}

	// Ordinary times and prices without credential context must survive.
	keep := "Check-in is at 15:00 and the total is $450. Quiet hours after 22:00. Parking is in garage spot 12."
	out := knowledge.RedactAccessSecrets(keep, secrets)
	for _, want := range []string{"15:00", "450", "22:00", "garage spot 12"} {
		if !strings.Contains(out, want) {
			t.Errorf("RedactAccessSecrets dropped harmless fact %q: %q", want, out)
		}
	}
}
