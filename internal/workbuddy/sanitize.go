package workbuddy

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// The speech endpoint rejects some Markdown outright (fenced code, tables,
// rules, HTML) and reads bare URLs aloud. Sanitize turns a rendered document
// into something the model can read naturally. Visual styling never reaches
// TTS, so only the text content matters.
var (
	fenceRe      = regexp.MustCompile("(?s)```.*?```")
	openFenceRe  = regexp.MustCompile("(?s)```.*$")
	commentRe    = regexp.MustCompile(`(?s)<!--.*?-->`)
	imageRe      = regexp.MustCompile(`!\[[^\]]*\]\([^)]*\)`)
	linkRe       = regexp.MustCompile(`\[([^\]]+)\]\([^)]*\)`)
	inlineCodeRe = regexp.MustCompile("`([^`]*)`")
	urlRe        = regexp.MustCompile(`https?://[^\s<>"'）)。，！？；：、]+`)
	tagRe        = regexp.MustCompile(`</?[A-Za-z][A-Za-z0-9-]*(?:\s[^<>]{0,300})?/?>`)
	headingRe    = regexp.MustCompile(`^\s{0,3}#{1,6}\s+`)
	quoteRe      = regexp.MustCompile(`^\s{0,3}>\s?`)
	bulletRe     = regexp.MustCompile(`^\s{0,3}[-*+]\s+`)
	numListRe    = regexp.MustCompile(`^\s{0,3}\d{1,3}[.)]\s+`)
	boldRe       = regexp.MustCompile(`\*\*([^*]+)\*\*`)
	underRe      = regexp.MustCompile(`__([^_]+)__`)
	italicRe     = regexp.MustCompile(`\*([^*\n]+)\*`)
	spaceRe      = regexp.MustCompile(`[ \t]+`)
	controlRe    = regexp.MustCompile("[\x00-\x08\x0b\x0c\x0e-\x1f\x7f]")
)

// Sanitize removes Markdown structure and URLs, keeping readable prose. It
// never returns empty input unchanged: callers must handle an empty result.
func Sanitize(text string) string {
	return sanitize(text, false)
}

func sanitize(text string, preserveParagraphs bool) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	text = strings.ReplaceAll(text, "\u200b", "")
	text = strings.ReplaceAll(text, "\ufeff", "")
	text = controlRe.ReplaceAllString(text, "")
	text = commentRe.ReplaceAllString(text, "")
	replacement := "。"
	if preserveParagraphs {
		replacement = "\n"
	}
	text = fenceRe.ReplaceAllString(text, replacement)
	text = openFenceRe.ReplaceAllString(text, replacement)
	text = imageRe.ReplaceAllString(text, "")
	text = linkRe.ReplaceAllString(text, "$1")
	text = inlineCodeRe.ReplaceAllString(text, "$1")
	text = urlRe.ReplaceAllString(text, "")
	text = tagRe.ReplaceAllString(text, "")

	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			if preserveParagraphs {
				out = append(out, "")
			}
			continue
		}
		if isTableRule(line) || isRule(line) {
			continue
		}
		if strings.HasPrefix(line, "|") && strings.HasSuffix(line, "|") {
			line = tableRow(line)
			if line == "" {
				continue
			}
		}
		line = headingRe.ReplaceAllString(line, "")
		line = quoteRe.ReplaceAllString(line, "")
		line = bulletRe.ReplaceAllString(line, "")
		line = numListRe.ReplaceAllString(line, "")
		line = boldRe.ReplaceAllString(line, "$1")
		line = underRe.ReplaceAllString(line, "$1")
		line = italicRe.ReplaceAllString(line, "$1")
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !preserveParagraphs && !endsWithPause(line) {
			line += "。"
		}
		out = append(out, line)
	}
	if preserveParagraphs {
		return strings.TrimSpace(strings.Join(out, "\n"))
	}
	text = strings.Join(out, "")
	text = spaceRe.ReplaceAllString(text, " ")
	text = collapsePauses(text)
	text = strings.TrimLeft(strings.TrimSpace(text), "。！？；，、：… ")
	return strings.TrimSpace(text)
}

// collapsePauses turns runs such as "。。" into one sentence end.
func collapsePauses(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	prev := rune(0)
	for _, r := range s {
		if r == prev && strings.ContainsRune("。！？!?", r) {
			continue
		}
		b.WriteRune(r)
		prev = r
	}
	return b.String()
}

func isTableRule(line string) bool {
	if !strings.Contains(line, "-") {
		return false
	}
	return strings.Trim(line, "|-: \t") == ""
}

// isRule reports a Markdown thematic break: three or more identical -, * or _
// characters, optionally separated by spaces. RE2 has no backreferences.
func isRule(line string) bool {
	line = strings.TrimSpace(line)
	if len(line) < 3 {
		return false
	}
	marker := line[0]
	if marker != '-' && marker != '*' && marker != '_' {
		return false
	}
	count := 0
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case ' ', '\t':
			continue
		case marker:
			count++
		default:
			return false
		}
	}
	return count >= 3
}

func tableRow(line string) string {
	cells := strings.Split(strings.Trim(line, "|"), "|")
	kept := make([]string, 0, len(cells))
	for _, cell := range cells {
		if cell = strings.TrimSpace(cell); cell != "" {
			kept = append(kept, cell)
		}
	}
	return strings.Join(kept, "，")
}

func endsWithPause(s string) bool {
	if s == "" {
		return false
	}
	r, _ := utf8.DecodeLastRuneInString(s)
	return strings.ContainsRune("。！？!?；;，,、：:…）)】》」\"'", r)
}

// Split breaks text into chunks the speech endpoint accepts. It prefers
// sentence boundaries and only hard-splits a sentence longer than limit.
func Split(text string, limit int) []string {
	if limit < 1 {
		limit = 1
	}
	var sentences []string
	var b strings.Builder
	for _, r := range text {
		b.WriteRune(r)
		if strings.ContainsRune("。！？!?；;…\n", r) {
			if s := strings.TrimSpace(b.String()); s != "" {
				sentences = append(sentences, s)
			}
			b.Reset()
		}
	}
	if s := strings.TrimSpace(b.String()); s != "" {
		sentences = append(sentences, s)
	}
	var chunks []string
	var cur strings.Builder
	curLen := 0
	flush := func() {
		if curLen == 0 {
			return
		}
		if s := finishChunk(cur.String()); s != "" {
			chunks = append(chunks, s)
		}
		cur.Reset()
		curLen = 0
	}
	for _, sentence := range sentences {
		n := utf8.RuneCountInString(sentence)
		if n > limit {
			flush()
			for _, part := range hardSplit(sentence, limit) {
				if s := finishChunk(part); s != "" {
					chunks = append(chunks, s)
				}
			}
			continue
		}
		if curLen+n > limit {
			flush()
		}
		cur.WriteString(sentence)
		curLen += n
	}
	flush()
	return chunks
}

func hardSplit(s string, limit int) []string {
	runes := []rune(s)
	var out []string
	for len(runes) > limit {
		cut := limit
		for i := limit - 1; i > limit/2; i-- {
			r := runes[i]
			if r == '，' || r == ',' || r == '、' || r == '；' || r == ';' {
				cut = i + 1
				break
			}
		}
		out = append(out, string(runes[:cut]))
		runes = runes[cut:]
	}
	if len(runes) > 0 {
		out = append(out, string(runes))
	}
	return out
}

// finishChunk trims a dangling separator so a chunk does not start with a
// pause and ends with sentence punctuation instead.
func finishChunk(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimRight(s, "，,、；;：:")
	if s == "" {
		return ""
	}
	if !endsWithPause(s) {
		s += "。"
	}
	return s
}
