package router

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// stripGroupMentions removes only configured routing names outside literals.
// Unknown mentions and messages without configured names remain unchanged.
func stripGroupMentions(text string, names ...string) string {
	firstAt := strings.IndexByte(text, '@')
	if firstAt < 0 || len(names) == 0 {
		return text
	}
	var out strings.Builder
	last := 0
	code := mentionCodeMask(text)
	protectMentionLiterals(text, code, names)
	trimLeading, trimTrailing := false, false
	first := strings.IndexFunc(text, func(r rune) bool { return !unicode.IsSpace(r) })
	lastContent := len(strings.TrimRightFunc(text, unicode.IsSpace))
	for i := firstAt; i < len(text); {
		_, size := utf8.DecodeRuneInString(text[i:])
		if code[i] || text[i] != '@' || !mentionBoundary(text, i) {
			i += size
			continue
		}
		end := mentionEnd(text, i, names)
		if end == i {
			i++
			continue
		}
		start := i
		nameEnd := end
		right := end
		for right < len(text) {
			r, n := utf8.DecodeRuneInString(text[right:])
			if !horizontalSpace(r) {
				break
			}
			right += n
		}
		end = right
		if right == nameEnd || right == len(text) || start <= first {
			for start > last {
				r, n := utf8.DecodeLastRuneInString(text[last:start])
				if !horizontalSpace(r) {
					break
				}
				start -= n
			}
		}
		trimLeading = trimLeading || start <= first
		trimTrailing = trimTrailing || end >= lastContent
		out.WriteString(text[last:start])
		last = end
		i = end
	}
	if last == 0 {
		return text
	}
	out.WriteString(text[last:])
	result := out.String()
	if strings.TrimSpace(result) == "" {
		return ""
	}
	if trimLeading {
		result = trimEmptyLeadingLines(result)
	}
	if trimTrailing {
		result = trimEmptyTrailingLines(result)
	}
	return result
}

func horizontalSpace(r rune) bool { return r != '\n' && r != '\r' && unicode.IsSpace(r) }

func mentionBoundary(text string, i int) bool {
	if i == 0 {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(text[:i])
	return unicode.IsSpace(r) || unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) || strings.ContainsRune("()[]{}（）【】，。！？；：、,;:!?\"'“”‘’", r)
}

// Match configured display names exactly, preferring the longest alias.
// Whitespace and sentence punctuation terminate mentions; syntax such as
// @Bot/path, @Bot.com and @Bot(...) remains literal.
func mentionEnd(text string, start int, names []string) int {
	end := start
	for _, name := range names {
		if name == "" || !strings.HasPrefix(text[start+1:], name) {
			continue
		}
		candidate := start + 1 + len(name)
		if candidate < len(text) {
			r, _ := utf8.DecodeRuneInString(text[candidate:])
			if !unicode.IsSpace(r) && !strings.ContainsRune(")]}）】】，。！？；：、,;!?\"'“”‘’", r) {
				continue
			}
		}
		if candidate > end {
			end = candidate
		}
	}
	return end
}

func fenceLineEnd(text string, pos int) bool {
	line := strings.SplitN(text[pos:], "\n", 2)[0]
	return strings.Trim(line, " \t\r") == ""
}

func escapedDelimiter(text string, pos int) bool {
	n := 0
	for pos > 0 && text[pos-1] == '\\' {
		n++
		pos--
	}
	return n%2 != 0
}

func trimEmptyLeadingLines(text string) string {
	for {
		i := strings.IndexByte(text, '\n')
		if i < 0 || strings.TrimSpace(text[:i]) != "" {
			return text
		}
		text = text[i+1:]
	}
}

func trimEmptyTrailingLines(text string) string {
	for {
		i := strings.LastIndexByte(text, '\n')
		if i < 0 || strings.TrimSpace(text[i+1:]) != "" {
			return text
		}
		text = strings.TrimSuffix(text[:i], "\r")
	}
}
