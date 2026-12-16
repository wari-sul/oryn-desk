package ai

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/wari-sul/oryn-desk/internal/knowledge"
)

// Numeric comparison follows the oryn-core guardrail pattern (see PR
// provenance): numbers compare by canonical value, UUID internals ignored.

var (
	grNumberRe       = regexp.MustCompile(`\d[\d,]*(?:\.\d+)?`)
	grGroupedRe      = regexp.MustCompile(`^\d{1,3}(?:,\d{2,3})*,\d{3}(?:\.\d+)?$`)
	grUUIDRe         = regexp.MustCompile(`(?i)\b[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}\b`)
	grTimeRe         = regexp.MustCompile(`(?i)\b(?:(\d{1,2}):(\d{2})(?::(\d{2}))?\s*([ap]m)?|(\d{1,2})\s*([ap]m))\b`)
	grCurrencySymRe  = regexp.MustCompile(`[$€£]\s*(\d[\d,]*(?:\.\d+)?)`)
	grCurrencyWordRe = regexp.MustCompile(`(?i)(\d[\d,]*(?:\.\d+)?)\s*(?:USD|EUR|GBP|CHF|dollars?|euros?|pounds?)\b`)
	grCredentialRe   = regexp.MustCompile(`(?i)\b(?:door\s*code|access\s*code|entry\s*code|wi-fi\s*password|wifi\s*password|passcode|keypad(?:\s*code)?|pin|code|password|passwort|passphrase|wifi|wi-fi|türcode|zugangscode|c[oó]digo|contrase[nñ]a|clave)\b[\s:=#\-]*(?:is\s+|es\s+|est\s+|ist\s+)?([A-Za-z0-9À-ÿ][A-Za-z0-9\-_À-ÿ]{1,})`)
	grQuantAfterRe   = regexp.MustCompile(`(?i)^[\s:*]*(?:%|percent|per\s*cent|fees?|deposits?|fines?|discounts?|charges?|guests?|nights?|hours?|hrs?|minutes?|mins?)\b`)
	grQuantBeforeRe  = regexp.MustCompile(`(?i)(?:fees?|charge|charges|deposit|fine|discount|price|cost|total|amount|guests?|nights?|hours?|minutes?|percent)\W{0,4}$`)
)

var credentialStopwords = map[string]bool{
	"is": true, "are": true, "was": true, "were": true,
	"will": true, "would": true, "can": true, "could": true,
	"should": true, "may": true, "might": true, "must": true,
	"isn": true, "aren": true, "wasn": true, "weren": true,
	"doesn": true, "don": true, "didn": true, "won": true,
	"couldn": true, "shouldn": true, "wouldn": true,
	"haven": true, "hasn": true, "hadn": true,
	"be": true, "available": true, "included": true, "listed": true,
	"known": true, "set": true, "stored": true, "located": true,
	"needed": true, "required": true, "currently": true, "still": true,
	"yet": true, "later": true, "not": true, "provided": true, "shared": true,
	"instructions": true, "instruction": true, "details": true, "detail": true,
	"information": true, "info": true, "on": true, "in": true, "at": true,
	"the": true, "for": true, "when": true, "before": true, "after": true,
	"your": true, "you": true, "guest": true, "guests": true, "check": true,
	"entrance": true, "entry": true, "access": true, "network": true,
	"name": true, "only": true, "once": true, "allowed": true, "release": true,
	"released": true, "cannot": true, "can't": true, "cant": true,
	"est": true, "ist": true, "heißt": true, "le": true, "la": true,
	"el": true, "der": true, "die": true, "das": true, "su": true, "ihr": true,
	"con": true, "avec": true, "daten": true, "datos": true, "detalles": true,
	"password": true, "passwort": true, "code": true, "pin": true,
	"passcode": true, "keypad": true,
}

// GuardrailFallback returns a localized safe reply with no factual claims.
func GuardrailFallback(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "es":
		return "Disculpe, necesito verificar ese detalle con el anfitrión antes de confirmarlo. Le responderé en breve."
	case "fr":
		return "Pardon, je dois vérifier ce détail auprès de l'hôte avant de le confirmer. Je reviendrai vers vous très vite."
	case "de":
		return "Entschuldigung, ich muss dieses Detail zuerst mit dem Gastgeber prüfen. Ich melde mich gleich wieder."
	default:
		return "Sorry, I need to verify that detail with the host before confirming. I will follow up shortly."
	}
}

// CheckGuardrail blocks ungrounded price, time, credential, and
// quantitative claims. Corpus comes only from ctx and toolOutputs.
func CheckGuardrail(reply string, ctx knowledge.PropertyContext, toolOutputs []string) GuardrailResult {
	corpus := groundedCorpus(ctx, toolOutputs)
	groundedNums := map[string]bool{}
	groundedTimes := map[int]bool{}
	groundedTokens := map[string]bool{}
	for _, src := range corpus {
		clean := grUUIDRe.ReplaceAllString(src, " ")
		for _, run := range grNumberRe.FindAllString(clean, -1) {
			for _, n := range canonicalNumbers(run) {
				groundedNums[n] = true
			}
		}
		for _, m := range grTimeRe.FindAllStringSubmatch(clean, -1) {
			if mins, ok := timeMatchMinutes(m); ok {
				groundedTimes[mins] = true
			}
		}
		for _, tok := range strings.FieldsFunc(strings.ToLower(src), func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
		}) {
			groundedTokens[tok] = true
		}
	}
	for _, v := range []string{ctx.DoorCode, ctx.WifiName, ctx.WifiPassword} {
		if ctx.AccessEligible && v != "" {
			groundedTokens[strings.ToLower(v)] = true
		}
	}

	violations := []string{}
	add := func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		for _, existing := range violations {
			if existing == msg {
				return
			}
		}
		violations = append(violations, msg)
	}

	cleanReply := grUUIDRe.ReplaceAllString(reply, " ")
	lowerReply := strings.ToLower(cleanReply)

	// Credential leak while not eligible: any credential value or
	// credential keyword followed by a code-like token is a violation.
	if !ctx.AccessEligible {
		for _, secret := range []string{ctx.DoorCode, ctx.WifiPassword, ctx.WifiName} {
			if secret != "" && strings.Contains(lowerReply, strings.ToLower(secret)) {
				add("access credential disclosed before eligibility window")
				break
			}
		}
	}
	credSpans := [][2]int{}
	for _, m := range grCredentialRe.FindAllStringSubmatchIndex(cleanReply, -1) {
		token := cleanReply[m[2]:m[3]]
		credSpans = append(credSpans, [2]int{m[2], m[3]})
		lowerTok := strings.ToLower(token)
		if credentialStopwords[lowerTok] || !looksLikeCredentialToken(token) {
			continue
		}
		if !ctx.AccessEligible {
			add("access credential %q disclosed before eligibility window", token)
			continue
		}
		if !groundedTokens[lowerTok] {
			add("ungrounded access credential %q", token)
		}
	}

	// Clock times.
	timeSpans := [][2]int{}
	for _, m := range grTimeRe.FindAllStringSubmatchIndex(cleanReply, -1) {
		timeSpans = append(timeSpans, [2]int{m[0], m[1]})
		// Rebuild submatches for parsing from indexes.
		groups := make([]string, 7)
		for i := 0; i < 7 && 2*i+1 < len(m); i++ {
			if m[2*i] >= 0 {
				groups[i] = cleanReply[m[2*i]:m[2*i+1]]
			}
		}
		mins, ok := timeMatchMinutes(groups)
		raw := cleanReply[m[0]:m[1]]
		if !ok || !groundedTimes[mins] {
			add("ungrounded time %q", raw)
		}
	}

	inSpan := func(start, end int, spans [][2]int) bool {
		for _, s := range spans {
			if start >= s[0] && end <= s[1] {
				return true
			}
		}
		return false
	}

	// Currency amounts.
	currencySpans := [][2]int{}
	checkAmount := func(raw string) {
		for _, n := range canonicalNumbers(raw) {
			if !groundedNums[n] {
				add("ungrounded amount %q", raw)
			}
		}
	}
	for _, m := range grCurrencySymRe.FindAllStringSubmatchIndex(cleanReply, -1) {
		currencySpans = append(currencySpans, [2]int{m[0], m[1]})
		checkAmount(cleanReply[m[2]:m[3]])
	}
	for _, m := range grCurrencyWordRe.FindAllStringSubmatchIndex(cleanReply, -1) {
		currencySpans = append(currencySpans, [2]int{m[0], m[1]})
		checkAmount(cleanReply[m[2]:m[3]])
	}

	// Quantitative claims: number touching a fee/guest/night/time unit word.
	for _, loc := range grNumberRe.FindAllStringIndex(cleanReply, -1) {
		if inSpan(loc[0], loc[1], timeSpans) || inSpan(loc[0], loc[1], currencySpans) ||
			inSpan(loc[0], loc[1], credSpans) {
			continue
		}
		before := cleanReply[maxInt(0, loc[0]-48):loc[0]]
		after := cleanReply[loc[1]:minInt(len(cleanReply), loc[1]+28)]
		if !grQuantBeforeRe.MatchString(before) && !grQuantAfterRe.MatchString(after) &&
			!grQuantAfterRe.MatchString(strings.TrimSpace(after)) {
			// Also catch a bare % directly after the number.
			if !strings.HasPrefix(strings.TrimSpace(after), "%") {
				continue
			}
		}
		raw := cleanReply[loc[0]:loc[1]]
		for _, n := range canonicalNumbers(raw) {
			if !groundedNums[n] {
				add("ungrounded quantity %q", raw)
			}
		}
	}

	result := GuardrailResult{Allowed: len(violations) == 0, Violations: violations}
	if len(violations) > 0 {
		result.Reason = strings.Join(violations, "; ")
	}
	if category, ok := DetectHardEscalation(reply); ok {
		result.Escalated = true
		result.EscalationCategory = category
	}
	return result
}

// looksLikeCredentialToken separates code-like values from ordinary prose
// after credential keywords ("password is recorded" is not a disclosure).
func looksLikeCredentialToken(token string) bool {
	letters, upper, internalUpper := 0, 0, false
	for i, r := range token {
		switch {
		case r >= '0' && r <= '9':
			return true
		case r == '-' || r == '_' || r == '#' || r == '@' || r == '!' || r == '$' || r == '%':
			return true
		case r >= 'A' && r <= 'Z':
			letters++
			upper++
			if i > 0 {
				internalUpper = true
			}
		case r >= 'a' && r <= 'z':
			letters++
		case r > 127:
			letters++
		}
	}
	if letters == 0 {
		return false
	}
	if upper == letters {
		return true
	}
	return internalUpper
}

func groundedCorpus(ctx knowledge.PropertyContext, toolOutputs []string) []string {
	corpus := []string{
		ctx.PropertyName, ctx.PropertyAddress, ctx.GuestName,
		ctx.CheckInTime, ctx.CheckOutTime, ctx.HouseRules,
		ctx.TotalAmount, ctx.Currency, ctx.ReservationStatus, ctx.HostTone,
	}
	if ctx.CheckIn != nil {
		corpus = append(corpus, ctx.CheckIn.Format("2006-01-02 15:04"), ctx.CheckIn.Format("2006-01-02"))
	}
	if ctx.CheckOut != nil {
		corpus = append(corpus, ctx.CheckOut.Format("2006-01-02 15:04"), ctx.CheckOut.Format("2006-01-02"))
	}
	for _, item := range ctx.Knowledge.Items {
		corpus = append(corpus, item.Source, item.FreeText, string(item.Fields))
	}
	if ctx.AccessEligible {
		corpus = append(corpus, ctx.DoorCode, ctx.WifiName, ctx.WifiPassword, ctx.AccessInstructions)
	}
	return append(corpus, toolOutputs...)
}

// timeMatchMinutes converts grTimeRe groups to minutes since midnight.
func timeMatchMinutes(m []string) (int, bool) {
	var hourStr, minStr, suffix string
	if len(m) >= 7 && m[1] != "" {
		hourStr, minStr, suffix = m[1], m[2], m[4]
	} else if len(m) >= 7 && m[5] != "" {
		hourStr, suffix = m[5], m[6]
		minStr = "0"
	} else {
		return 0, false
	}
	hour, err1 := strconv.Atoi(hourStr)
	minute, err2 := strconv.Atoi(minStr)
	if err1 != nil || err2 != nil || hour < 0 || minute < 0 || minute > 59 {
		return 0, false
	}
	switch strings.ToLower(suffix) {
	case "pm":
		if hour < 12 {
			hour += 12
		}
	case "am":
		if hour == 12 {
			hour = 0
		}
	}
	if hour > 23 {
		return 0, false
	}
	return hour*60 + minute, true
}

// canonicalNumbers splits a number match into comparable values:
// grouped thousands join, other commas split, trailing zeros drop.
func canonicalNumbers(run string) []string {
	parts := []string{run}
	if !grGroupedRe.MatchString(run) {
		parts = strings.Split(run, ",")
	} else {
		parts = []string{strings.ReplaceAll(run, ",", "")}
	}
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		out = append(out, canonicalDecimal(p))
	}
	return out
}

func canonicalDecimal(p string) string {
	if strings.Contains(p, ".") {
		p = strings.TrimRight(strings.TrimRight(p, "0"), ".")
	}
	p = strings.TrimLeft(p, "0")
	if p == "" || p == "." {
		return "0"
	}
	return p
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
