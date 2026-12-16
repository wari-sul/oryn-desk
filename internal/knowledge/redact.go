package knowledge

import (
	"encoding/json"
	"regexp"
	"strings"
)

// Access-secret redaction for guests who are not eligible to receive
// credentials. Hosts sometimes type codes into SOP free text or the
// check-in notes form field; those notes must never reach the AI prompt
// (and therefore a guest) before the pre-check-in window opens.

var (
	redactSentenceRe = regexp.MustCompile(`[^.!?\n]+(?:[.!?]+)?`)
	redactTokenRe    = regexp.MustCompile(`[A-Za-z0-9À-ÿ][A-Za-z0-9\-_#@!À-ÿ]*`)
	redactPinRe      = regexp.MustCompile(`(?i)\bpin\b`)
)

type redactSegment struct {
	start     int // byte offset of the segment in the original text
	end       int
	line      int
	indicator bool
	codeLike  bool
	known     bool
}

// RedactAccessSecrets drops, fail-closed, any sentence that carries a
// known secret value or mentions a credential (code, combination, key
// box, lockbox, keypad, password and equivalents) together with a
// code-like token, plus adjacent label/code line pairs. Only the dropped
// segments are removed: all other text (line breaks, tables, URLs,
// decimals) is preserved byte for byte. Ordinary times and prices
// without credential context are kept: the token scan splits on
// punctuation, so "15:00" never reads as a code.
func RedactAccessSecrets(text string, secrets []string) string {
	if strings.TrimSpace(text) == "" {
		return text
	}
	var segs []redactSegment
	lineStart := 0
	for li, line := range strings.Split(text, "\n") {
		for _, loc := range redactSentenceRe.FindAllStringIndex(line, -1) {
			seg := line[loc[0]:loc[1]]
			if strings.TrimSpace(seg) == "" {
				continue
			}
			s := redactSegment{start: lineStart + loc[0], end: lineStart + loc[1], line: li}
			lowerFolded := foldRedactAccents(strings.ToLower(seg))
			s.indicator = hasCredentialIndicator(lowerFolded)
			for _, secret := range secrets {
				if len(secret) >= 3 && strings.Contains(strings.ToLower(seg), strings.ToLower(secret)) {
					s.known = true
					break
				}
			}
			for _, tok := range redactTokenRe.FindAllString(seg, -1) {
				if codeLikeRedactToken(tok) {
					s.codeLike = true
					break
				}
			}
			segs = append(segs, s)
		}
		lineStart += len(line) + 1 // +1 for the "\n" removed by Split
	}
	drop := make([]bool, len(segs))
	for i, s := range segs {
		drop[i] = s.known || (s.indicator && s.codeLike)
	}
	// Label on one line, code on the next (or the reverse): drop both.
	for i := 0; i+1 < len(segs); i++ {
		a, b := segs[i], segs[i+1]
		if b.line != a.line+1 {
			continue
		}
		if (a.indicator && b.codeLike) || (a.codeLike && b.indicator) {
			drop[i] = true
			drop[i+1] = true
		}
	}
	// Rebuild from the original spans: gaps between segments (newlines,
	// stray terminators) and kept segments pass through verbatim.
	var b strings.Builder
	b.Grow(len(text))
	pos := 0
	for i, s := range segs {
		if s.start > pos {
			b.WriteString(text[pos:s.start])
		}
		if !drop[i] {
			b.WriteString(text[s.start:s.end])
		}
		pos = s.end
	}
	b.WriteString(text[pos:])
	return b.String()
}

func foldRedactAccents(s string) string {
	repl := strings.NewReplacer(
		"á", "a", "à", "a", "â", "a", "ä", "a",
		"é", "e", "è", "e", "ë", "e", "ê", "e",
		"í", "i", "ì", "i", "ï", "i", "î", "i",
		"ó", "o", "ò", "o", "ö", "o", "ô", "o",
		"ú", "u", "ù", "u", "ü", "u", "û", "u",
		"ñ", "n", "ç", "c", "ß", "ss",
	)
	return repl.Replace(s)
}

// hasCredentialIndicator matches folded lowercase text. "code" alone is
// an indicator: hosts write "code for the front door", "code: 4821",
// "le code est", "código es" (folded), "der Code ist" alike.
func hasCredentialIndicator(lowerFolded string) bool {
	for _, ind := range []string{
		"code", "codigo", "combination", "combinacion", "combinaison", "kombination",
		"combo", "key box", "keybox", "key safe", "keysafe",
		"lockbox", "lock box", "keypad", "password", "passwort",
		"passcode", "contrasena", "clave", "digicode",
		"schlusselbox", "caja de llaves", "boite a cles",
	} {
		if strings.Contains(lowerFolded, ind) {
			return true
		}
	}
	return redactPinRe.MatchString(lowerFolded)
}

func codeLikeRedactToken(tok string) bool {
	digits, letters := 0, 0
	for _, r := range tok {
		switch {
		case r >= '0' && r <= '9':
			digits++
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r > 127:
			letters++
		}
	}
	if digits >= 3 {
		return true
	}
	if strings.ContainsAny(tok, "-_#@!") && letters >= 3 {
		return true
	}
	return digits >= 1 && letters >= 3
}

// RedactKnowledgeBundle scrubs a copy-ready bundle in place: access-shaped
// form fields are dropped entirely, and free text / remaining string
// values lose secret-bearing sentences.
func RedactKnowledgeBundle(bundle *KnowledgeBundle, secrets []string) {
	if bundle == nil {
		return
	}
	for i := range bundle.Items {
		bundle.Items[i].FreeText = RedactAccessSecrets(bundle.Items[i].FreeText, secrets)
		if len(bundle.Items[i].Fields) > 0 {
			bundle.Items[i].Fields = redactFields(bundle.Items[i].Fields, secrets)
		}
	}
}

func isAccessFieldKey(key string) bool {
	norm := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, strings.ToLower(key))
	for _, frag := range []string{
		"access", "lockbox", "doorcode", "wifipassword", "wifiname",
		"password", "passcode", "passwort", "keypad", "pincode",
		"checkinnotes", "checkinnote", "combination", "keybox", "keysafe",
	} {
		if strings.Contains(norm, frag) {
			return true
		}
	}
	return false
}

func redactFields(raw json.RawMessage, secrets []string) json.RawMessage {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return json.RawMessage(RedactAccessSecrets(string(raw), secrets))
	}
	out := redactValue(v, secrets)
	b, err := json.Marshal(out)
	if err != nil {
		return raw
	}
	return b
}

func redactValue(v any, secrets []string) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			if isAccessFieldKey(k) {
				continue
			}
			out[k] = redactValue(val, secrets)
		}
		return out
	case []any:
		out := make([]any, 0, len(t))
		for _, val := range t {
			out = append(out, redactValue(val, secrets))
		}
		return out
	case string:
		return RedactAccessSecrets(t, secrets)
	default:
		return v
	}
}
