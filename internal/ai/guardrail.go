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
	grHourTimeRe     = regexp.MustCompile(`(?i)\b(\d{1,2})\s*h\s*(\d{2})\b`)
	grCurrencySymRe  = regexp.MustCompile(`[$€£]\s*(\d[\d,]*(?:\.\d+)?)`)
	grCurrencyWordRe = regexp.MustCompile(`(?i)(\d[\d,]*(?:\.\d+)?)\s*(?:USD|EUR|GBP|CHF|dollars?|euros?|pounds?)\b`)

	grCredentialKeywordRe = regexp.MustCompile(`(?i)\b(?:door\s*code|access\s*code|entry\s*code|wi-fi\s*password|wifi\s*password|mot\s*de\s*passe|passcode|keypad(?:\s*code)?|password|passwort|passphrase|pin|code|wifi|wi-fi|türcode|zugangscode|c[oó]digo|contrase[nñ]a|clave)\b`)
	grCredentialTokenRe   = regexp.MustCompile(`[A-Za-z0-9À-ÿ][A-Za-z0-9\-_À-ÿ]*`)
	grCodeVerbRe          = regexp.MustCompile(`(?i)\b(?:use|enter|type|press|tap|try|punch|key)\s+(?:in\s+)?([A-Za-z0-9][A-Za-z0-9\-#]{2,})`)
	grCodeNearAccessRe    = regexp.MustCompile(`(?i)\b([A-Za-z0-9][A-Za-z0-9\-#]{2,})\s+(?:on|at|into|for|in)\s+(?:the\s+)?(?:keypad|door\s*lock|lock|door\s*code|entry\s*code|access\s*code)\b`)
	grAccessWordRe        = regexp.MustCompile(`(?i)\b(?:keypad|door|lock|entry|access|entrance|gate)\b`)

	grQuantAfterRe  = regexp.MustCompile(`(?i)^[\s:*\/]*(?:%|(?:percent|per\s*cent|per\s*(?:night|stay|week|month|day|hour|guest|person|room)|a\s*night|nightly|weekly|monthly|daily|hourly|each|apiece|fees?|deposits?|fines?|discounts?|charges?|guests?|nights?|hours?|hrs?|minutes?|mins?)\b)`)
	grQuantBeforeRe = regexp.MustCompile(`(?i)(?:fees?|charge|charges|deposit|fine|discount|price|cost|total|amount|rate|rent|balance|guests?|nights?|hours?|minutes?|percent)(?:\s+(?:is|are|was|were|of))?\W{0,4}$`)
	grMoneyBeforeRe = regexp.MustCompile(`(?i)(?:fees?|charges?|deposits?|prices?|costs?|totals?|amounts?|rates?|rent|balance|discounts?|fines?|payments?|paid|[$€£])(?:\s+(?:is|are|was|were|of))?\W{0,4}$`)
	grMoneyAfterRe  = regexp.MustCompile(`(?i)^[\s:*]*(?:USD|EUR|GBP|CHF|dollars?|euros?|pounds?|[$€£])`)
)

// Fillers sit between a credential keyword and the value it introduces
// ("the door code will be 9999").
var credentialFillers = map[string]bool{
	"is": true, "are": true, "was": true, "were": true,
	"will": true, "would": true, "can": true, "could": true,
	"should": true, "may": true, "might": true, "must": true,
	"be": true, "been": true, "being": true,
	"now": true, "currently": true, "still": true,
	"the": true, "your": true, "our": true, "my": true,
	"number": true, "numbers": true, "digit": true, "digits": true,
	"going": true, "to": true, "of": true, "for": true, "on": true,
	"in": true, "at": true, "as": true, "by": true, "via": true,
	"from": true, "with": true, "here": true, "there": true,
	"please": true, "just": true, "only": true, "once": true,
	"then": true, "so": true, "very": true, "really": true,
	"exactly": true, "around": true, "approximately": true,
	"probably": true, "likely": true, "maybe": true, "perhaps": true,
	"also": true, "set": true, "when": true, "before": true, "after": true,
	"you": true,
	"es":  true, "est": true, "ist": true, "heißt": true, "heisst": true,
	"esta": true, "está": true, "sera": true, "ser": true, "être": true, "etre": true,
	"son": true, "sont": true, "le": true, "la": true, "el": true,
	"der": true, "die": true, "das": true, "su": true, "tu": true,
	"se": true, "va": true, "con": true, "avec": true, "de": true,
	"du": true, "des": true, "d": true, "del": true, "les": true,
	"un": true, "una": true, "en": true,
}

// A negation after a credential keyword means no value is asserted.
var credentialNegations = map[string]bool{
	"not": true, "no": true, "never": true, "without": true,
	"isn": true, "aren": true, "wasn": true, "weren": true,
	"doesn": true, "don": true, "didn": true, "won": true,
	"couldn": true, "shouldn": true, "wouldn": true,
	"haven": true, "hasn": true, "hadn": true,
	"cannot": true, "cant": true, "t": true,
	"sin": true, "kein": true, "nicht": true, "pas": true, "jamais": true,
	"ningun": true, "ninguna": true,
}

// Status, place, and scheme words are not asserted credential values.
var credentialNonValues = map[string]bool{
	"available": true, "included": true, "listed": true, "known": true,
	"stored": true, "located": true, "needed": true, "required": true,
	"yet": true, "later": true, "provided": true, "shared": true,
	"instructions": true, "instruction": true, "details": true,
	"detail": true, "information": true, "info": true,
	"guest": true, "guests": true, "check": true, "entrance": true,
	"entry": true, "access": true, "network": true, "name": true,
	"allowed": true, "release": true, "released": true,
	"daten": true, "datos": true, "detalles": true,
	"password": true, "passwort": true, "code": true, "pin": true,
	"passcode": true, "keypad": true,
	"recorded": true, "written": true, "printed": true, "attached": true,
	"shown": true, "displayed": true, "sent": true, "emailed": true,
	"texted": true, "changed": true, "reset": true, "generated": true,
	"created": true, "chosen": true, "kept": true, "saved": true,
	"protected": true, "secured": true, "secure": true, "private": true,
	"personal": true, "unique": true, "default": true, "temporary": true,
	"valid": true, "expired": true, "expires": true, "correct": true,
	"wrong": true, "incorrect": true, "same": true, "different": true,
	"case": true, "sensitive": true, "below": true, "above": true,
	"closer": true, "soon": true, "followed": true, "follow": true,
	"host": true, "owner": true, "manager": true, "team": true,
	"support": true, "app": true, "email": true, "text": true,
	"message": true, "listing": true, "property": true, "unit": true,
	"door": true, "lock": true, "key": true, "keys": true,
	"wifi": true, "wi": true, "fi": true, "arrival": true,
	"welcome": true, "checkin": true,
	"router": true, "sticker": true, "label": true, "card": true,
	"fridge": true, "manual": true, "book": true, "binder": true,
	"envelope": true, "keychain": true, "wallet": true, "back": true,
	"side": true, "bottom": true, "top": true, "inside": true,
	"outside": true, "under": true, "behind": true, "near": true,
	"next": true, "weak": true, "strong": true, "last": true, "first": true,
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
	groundedMoney := map[string]bool{}
	groundedTimes := map[int]bool{}
	groundedTokens := map[string]bool{}
	for _, src := range corpus {
		collectCorpusGrounding(src, groundedNums, groundedMoney, groundedTimes, groundedTokens)
	}
	for _, v := range []string{ctx.DoorCode, ctx.WifiName, ctx.WifiPassword} {
		if ctx.AccessEligible && v != "" {
			if v == ctx.DoorCode && ctx.DoorCodeMode == knowledge.DoorCodeModeNone {
				continue
			}
			groundedTokens[strings.ToLower(v)] = true
		}
	}
	for _, n := range grNumberRe.FindAllString(ctx.TotalAmount, -1) {
		addCanonical(groundedMoney, n)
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

	// Clock times first: credentials skip numbers inside them.
	type timeClaim struct {
		span [2]int
		mins int
		ok   bool
		raw  string
	}
	var timeClaims []timeClaim
	timeSpans := [][2]int{}
	for _, m := range grTimeRe.FindAllStringSubmatchIndex(cleanReply, -1) {
		mins, ok := timeMatchMinutes(submatchGroups(cleanReply, m, 7))
		timeClaims = append(timeClaims, timeClaim{[2]int{m[0], m[1]}, mins, ok, cleanReply[m[0]:m[1]]})
		timeSpans = append(timeSpans, [2]int{m[0], m[1]})
	}
	for _, m := range grHourTimeRe.FindAllStringSubmatchIndex(cleanReply, -1) {
		mins, ok := hourMatchMinutes(cleanReply, m)
		timeClaims = append(timeClaims, timeClaim{[2]int{m[0], m[1]}, mins, ok, cleanReply[m[0]:m[1]]})
		timeSpans = append(timeSpans, [2]int{m[0], m[1]})
	}

	// Currency amounts.
	currencySpans := [][2]int{}
	checkAmount := func(raw string) {
		for _, n := range canonicalNumbers(raw) {
			if !groundedMoney[n] {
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

	credSpans := scanCredentialClaims(cleanReply, ctx, groundedTokens, add)
	credSpans = append(credSpans, scanAssertedCodes(cleanReply, timeSpans, credSpans, ctx, groundedTokens, add)...)

	for _, claim := range timeClaims {
		if !claim.ok || !groundedTimes[claim.mins] {
			add("ungrounded time %q", claim.raw)
		}
	}

	// Quantitative claims: number touching a fee/guest/night/time unit word.
	for _, loc := range grNumberRe.FindAllStringIndex(cleanReply, -1) {
		if withinSpan(loc[0], loc[1], timeSpans) || withinSpan(loc[0], loc[1], currencySpans) ||
			withinSpan(loc[0], loc[1], credSpans) {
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
	return result
}

// collectCorpusGrounding separates grounded numbers by claim kind so a
// clock time cannot ground a price and a parking spot cannot ground a fee.
func collectCorpusGrounding(src string, quantities, money map[string]bool, times map[int]bool, tokens map[string]bool) {
	clean := grUUIDRe.ReplaceAllString(src, " ")
	timeSpans := [][2]int{}
	for _, m := range grTimeRe.FindAllStringSubmatchIndex(clean, -1) {
		timeSpans = append(timeSpans, [2]int{m[0], m[1]})
		if mins, ok := timeMatchMinutes(submatchGroups(clean, m, 7)); ok {
			times[mins] = true
		}
	}
	for _, m := range grHourTimeRe.FindAllStringSubmatchIndex(clean, -1) {
		timeSpans = append(timeSpans, [2]int{m[0], m[1]})
		if mins, ok := hourMatchMinutes(clean, m); ok {
			times[mins] = true
		}
	}
	for _, m := range grCurrencySymRe.FindAllStringSubmatchIndex(clean, -1) {
		addCanonical(money, clean[m[2]:m[3]])
	}
	for _, m := range grCurrencyWordRe.FindAllStringSubmatchIndex(clean, -1) {
		addCanonical(money, clean[m[2]:m[3]])
	}
	for _, loc := range grNumberRe.FindAllStringIndex(clean, -1) {
		if withinSpan(loc[0], loc[1], timeSpans) {
			continue
		}
		before := clean[maxInt(0, loc[0]-48):loc[0]]
		after := clean[loc[1]:minInt(len(clean), loc[1]+28)]
		quantBefore := grQuantBeforeRe.MatchString(before)
		quantAfter := grQuantAfterRe.MatchString(after) || grQuantAfterRe.MatchString(strings.TrimSpace(after))
		percent := strings.HasPrefix(strings.TrimSpace(after), "%")
		if !quantBefore && !quantAfter && !percent {
			continue
		}
		run := clean[loc[0]:loc[1]]
		addCanonical(quantities, run)
		if (quantBefore && grMoneyBeforeRe.MatchString(before)) || (quantAfter && grMoneyAfterRe.MatchString(after)) {
			addCanonical(money, run)
		}
	}
	for _, tok := range strings.FieldsFunc(strings.ToLower(src), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	}) {
		tokens[tok] = true
	}
}

func scanCredentialClaims(text string, ctx knowledge.PropertyContext, grounded map[string]bool, add func(string, ...any)) [][2]int {
	var spans [][2]int
	for _, m := range grCredentialKeywordRe.FindAllStringIndex(text, -1) {
		keyword := strings.ToLower(strings.Join(strings.Fields(text[m[0]:m[1]]), " "))
		tok, start, end, ok := credentialCandidate(text[m[1]:], 12)
		if !ok {
			continue
		}
		secretStyle := secretStyleKeyword(keyword)
		if !looksLikeCredentialToken(tok) && !(secretStyle && plausibleLowercaseCredential(tok)) {
			continue
		}
		spans = append(spans, [2]int{m[1] + start, m[1] + end})
		if !ctx.AccessEligible {
			add("access credential %q disclosed before eligibility window", tok)
			continue
		}
		if !credentialGrounded(tok, grounded) {
			add("ungrounded access credential %q", tok)
		}
	}
	return spans
}

// credentialCandidate walks past fillers to the first asserted value.
// A negation or status word ends the search for that keyword.
func credentialCandidate(rest string, maxTokens int) (tok string, start, end int, ok bool) {
	prevEnd := 0
	for n, tm := range grCredentialTokenRe.FindAllStringIndex(rest, -1) {
		if n >= maxTokens {
			return "", 0, 0, false
		}
		if strings.ContainsAny(rest[prevEnd:tm[0]], ".;!?\n") {
			return "", 0, 0, false
		}
		prevEnd = tm[1]
		tok = rest[tm[0]:tm[1]]
		lower := strings.ToLower(tok)
		if credentialNegations[lower] || credentialNonValues[lower] {
			return "", 0, 0, false
		}
		if credentialFillers[lower] {
			continue
		}
		return tok, tm[0], tm[1], true
	}
	return "", 0, 0, false
}

// scanAssertedCodes catches code-like values placed before the access word
// ("Use 9999 on the keypad") where the keyword-first scan sees nothing.
func scanAssertedCodes(text string, timeSpans, credSpans [][2]int, ctx knowledge.PropertyContext, grounded map[string]bool, add func(string, ...any)) [][2]int {
	var spans [][2]int
	check := func(tok string, loc [2]int, requireAccessWord bool) {
		if withinSpan(loc[0], loc[1], timeSpans) || withinSpan(loc[0], loc[1], credSpans) {
			return
		}
		if !codeLikeToken(tok) {
			return
		}
		start, end := sentenceBounds(text, loc[0], loc[1])
		if requireAccessWord && !grAccessWordRe.MatchString(text[start:end]) {
			return
		}
		if accessIdentifierLabel(text[start:loc[0]]) {
			return
		}
		for _, span := range spans {
			if span == loc {
				return
			}
		}
		spans = append(spans, loc)
		if !ctx.AccessEligible {
			add("access credential %q disclosed before eligibility window", tok)
			return
		}
		if !credentialGrounded(tok, grounded) {
			add("ungrounded access credential %q", tok)
		}
	}
	for _, m := range grCodeVerbRe.FindAllStringSubmatchIndex(text, -1) {
		check(text[m[2]:m[3]], [2]int{m[2], m[3]}, true)
	}
	for _, m := range grCodeNearAccessRe.FindAllStringSubmatchIndex(text, -1) {
		check(text[m[2]:m[3]], [2]int{m[2], m[3]}, false)
	}
	return spans
}

func sentenceBounds(text string, start, end int) (int, int) {
	sentStart := strings.LastIndexAny(text[:start], ".;!?\n") + 1
	sentEnd := len(text)
	if i := strings.IndexAny(text[end:], ".;!?\n"); i >= 0 {
		sentEnd = end + i
	}
	return sentStart, sentEnd
}

func accessIdentifierLabel(before string) bool {
	words := strings.Fields(strings.ToLower(before))
	if len(words) == 0 {
		return false
	}
	label := strings.Trim(words[len(words)-1], ".,:;#$()[]")
	switch label {
	case "unit", "apt", "apartment", "room", "suite", "floor", "gate",
		"space", "spot", "building", "bldg", "street", "st", "zip", "postal",
		"phone", "tel", "year", "age", "guests", "guest", "nights", "night",
		"hours", "hour", "minutes", "people", "person", "km", "miles", "mile",
		"sqft", "m2":
		return true
	}
	return false
}

func codeLikeToken(tok string) bool {
	digits := 0
	for _, r := range tok {
		if r >= '0' && r <= '9' {
			digits++
		}
	}
	return digits >= 3 || strings.Contains(tok, "#")
}

func credentialGrounded(token string, grounded map[string]bool) bool {
	t := strings.ToLower(token)
	if grounded[t] {
		return true
	}
	if trimmed := strings.TrimRight(t, "#"); trimmed != t && grounded[trimmed] {
		return true
	}
	return false
}

func secretStyleKeyword(keyword string) bool {
	switch strings.ToLower(strings.Join(strings.Fields(keyword), " ")) {
	case "password", "passwort", "passphrase", "passcode",
		"wi-fi password", "wifi password", "contraseña", "contrasena",
		"clave", "mot de passe":
		return true
	}
	return false
}

// plausibleLowercaseCredential accepts a lowercase asserted secret
// ("the password is sunshine") while code-like tokens use the shape check.
func plausibleLowercaseCredential(tok string) bool {
	letters := 0
	for _, r := range tok {
		switch {
		case r >= 'a' && r <= 'z', r > 127:
			letters++
		case r >= '0' && r <= '9', r == '-', r == '_':
			return true
		default:
			return false
		}
	}
	return letters >= 3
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
		ctx.PropertyName, ctx.GuestName,
		ctx.CheckInTime, ctx.CheckOutTime, ctx.HouseRules,
		ctx.TotalAmount, ctx.Currency, ctx.ReservationStatus, ctx.HostTone,
	}
	if addressVisible(ctx) {
		corpus = append(corpus, ctx.PropertyAddress)
	}
	if ctx.CheckIn != nil {
		corpus = append(corpus, formatInPropertyTZ(*ctx.CheckIn, ctx.Timezone), formatPropertyDate(*ctx.CheckIn, ctx.Timezone))
	}
	if ctx.CheckOut != nil {
		corpus = append(corpus, formatInPropertyTZ(*ctx.CheckOut, ctx.Timezone), formatPropertyDate(*ctx.CheckOut, ctx.Timezone))
	}
	for _, item := range ctx.Knowledge.Items {
		// Host-only knowledge never grounds a guest-facing claim, and host
		// reply instructions are deliberately excluded from the corpus.
		if !knowledge.GuestVisible(item.Visibility) {
			continue
		}
		corpus = append(corpus, item.Source, item.Title, item.FreeText, string(item.Fields))
	}
	if ctx.AccessEligible {
		if ctx.DoorCodeMode != knowledge.DoorCodeModeNone {
			corpus = append(corpus, ctx.DoorCode)
		}
		corpus = append(corpus, ctx.WifiName, ctx.WifiPassword, ctx.AccessInstructions)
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

// hourMatchMinutes parses the "15h00" form.
func hourMatchMinutes(text string, m []int) (int, bool) {
	hour, err1 := strconv.Atoi(text[m[2]:m[3]])
	minute, err2 := strconv.Atoi(text[m[4]:m[5]])
	if err1 != nil || err2 != nil || hour > 23 || minute > 59 {
		return 0, false
	}
	return hour*60 + minute, true
}

func submatchGroups(text string, m []int, n int) []string {
	groups := make([]string, n)
	for i := 0; i < n && 2*i+1 < len(m); i++ {
		if m[2*i] >= 0 {
			groups[i] = text[m[2*i]:m[2*i+1]]
		}
	}
	return groups
}

func withinSpan(start, end int, spans [][2]int) bool {
	for _, s := range spans {
		if start >= s[0] && end <= s[1] {
			return true
		}
	}
	return false
}

func addCanonical(dst map[string]bool, run string) {
	for _, n := range canonicalNumbers(run) {
		dst[n] = true
	}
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
