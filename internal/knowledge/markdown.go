package knowledge

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// MaxMarkdownBytes caps one imported document at 200 KB.
const MaxMarkdownBytes = 200 * 1024

// ParsedSection is one section split from a markdown document. SuspectLines
// holds body lines that look like passwords or codes; the host should review
// them before making the section guest-visible.
type ParsedSection struct {
	Title        string
	Body         string
	SuspectLines []string
}

var (
	suspectIndicatorRe = regexp.MustCompile(`(?i)\b(password|passcode|passwort|pin|code|codigo|wi-?fi|keypad|lockbox|door code|access code)\b`)
	suspectTokenRe     = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9\-_#@!]*`)
)

// ParseMarkdown splits doc on level-2 headings (lines starting with "## ").
// Level-3 headings, tables, and other lines stay inside their section. Text
// before the first level-2 heading becomes an "Introduction" section (titled
// by a leading "# " heading when present). It is pure and performs no I/O.
func ParseMarkdown(doc string) ([]ParsedSection, error) {
	if len(doc) > MaxMarkdownBytes {
		return nil, fmt.Errorf("%w: document is %d bytes, max %d", ErrValidation, len(doc), MaxMarkdownBytes)
	}
	lines := strings.Split(strings.ReplaceAll(doc, "\r\n", "\n"), "\n")
	var sections []ParsedSection
	var cur *ParsedSection
	var bodyLines []string
	flush := func() {
		if cur == nil {
			return
		}
		cur.Body = strings.Trim(strings.Join(bodyLines, "\n"), "\n")
		cur.Body = strings.TrimSpace(cur.Body)
		cur.SuspectLines = suspectCredentialLines(cur.Body)
		sections = append(sections, *cur)
		cur = nil
		bodyLines = nil
	}
	for _, line := range lines {
		if strings.HasPrefix(line, "## ") {
			flush()
			title := strings.TrimSpace(strings.TrimPrefix(line, "## "))
			cur = &ParsedSection{Title: title}
			continue
		}
		if cur == nil {
			if strings.TrimSpace(line) == "" {
				continue
			}
			if strings.HasPrefix(line, "# ") {
				if t := strings.TrimSpace(strings.TrimPrefix(line, "# ")); t != "" {
					cur = &ParsedSection{Title: t}
					continue
				}
			}
			cur = &ParsedSection{Title: "Introduction"}
		}
		bodyLines = append(bodyLines, line)
	}
	flush()
	if len(sections) == 0 {
		return []ParsedSection{}, nil
	}
	return sections, nil
}

func suspectCredentialLines(body string) []string {
	var out []string
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if !suspectIndicatorRe.MatchString(trimmed) {
			continue
		}
		for _, tok := range suspectTokenRe.FindAllString(trimmed, -1) {
			if codeLikeSuspectToken(tok) {
				out = append(out, trimmed)
				break
			}
		}
	}
	return out
}

func codeLikeSuspectToken(tok string) bool {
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

func runeLen(s string) int { return utf8.RuneCountInString(s) }
