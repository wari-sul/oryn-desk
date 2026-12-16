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
)

// RedactAccessSecrets drops sentences that carry a known secret value or a
// credential keyword next to a code-like token, and keeps the rest.
func RedactAccessSecrets(text string, secrets []string) string {
	if strings.TrimSpace(text) == "" {
		return text
	}
	var kept []string
	for _, seg := range redactSentenceRe.FindAllString(text, -1) {
		if segmentHasSecret(seg, secrets) {
			continue
		}
		if trimmed := strings.TrimSpace(seg); trimmed != "" {
			kept = append(kept, trimmed)
		}
	}
	return strings.Join(kept, " ")
}

func segmentHasSecret(seg string, secrets []string) bool {
	lower := strings.ToLower(seg)
	for _, secret := range secrets {
		if len(secret) >= 3 && strings.Contains(lower, strings.ToLower(secret)) {
			return true
		}
	}
	if !hasCredentialIndicator(lower) {
		return false
	}
	for _, tok := range redactTokenRe.FindAllString(seg, -1) {
		if codeLikeRedactToken(tok) {
			return true
		}
	}
	return false
}

func hasCredentialIndicator(lower string) bool {
	for _, ind := range []string{
		"door code", "access code", "entry code", "gate code", "lockbox",
		"keypad", "pin code", "passcode", "password", "passwort",
		"code is", "code:", "codigo", "contrase", "clave",
		"zugangscode", "türcode", "turcode", "schlüsselcode", "schlusselcode",
	} {
		if strings.Contains(lower, ind) {
			return true
		}
	}
	return false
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
		"checkinnotes", "checkinnote",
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
