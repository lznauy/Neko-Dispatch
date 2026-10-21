package router

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Protect complete URI tokens, including punctuation inside their path/query.
// A local check on the character preceding @ cannot tell URLs from mentions.
var mentionURI = regexp.MustCompile("(?i)[a-z][a-z0-9+.-]*://[^\\s\\p{Z}<>\"`]+")

// Preserve email-shaped literals, including international and quoted local
// parts. If a dotted bot name is attached to prose, prefer preserving text
// over guessing whether it is an email or a routing mention.
var mentionEmail = regexp.MustCompile("(?:[\\p{L}\\p{N}.!#$%&'*+/=?^_`{|}~-]+|\"(?:\\\\.|[^\"\\\\\\r\\n])+\")@[\\p{L}\\p{N}-]+(?:\\.[\\p{L}\\p{N}-]+)+")

func protectMentionLiterals(text string, mask []bool, names []string) {
	for _, literal := range []*regexp.Regexp{mentionURI, mentionEmail} {
		for _, span := range literal.FindAllStringIndex(text, -1) {
			for i := span[0]; i < span[1]; i++ {
				mask[i] = true
			}
		}
	}
	// Find a command after routing mentions, without first rewriting its path.
	pos := 0
	for pos < len(text) {
		for pos < len(text) {
			r, n := utf8.DecodeRuneInString(text[pos:])
			if !unicode.IsSpace(r) {
				break
			}
			pos += n
		}
		if pos >= len(text) || mask[pos] {
			return
		}
		if text[pos] != '@' {
			break
		}
		end := mentionEnd(text, pos, names)
		if end == pos {
			return
		}
		pos = end
	}
	if !strings.HasPrefix(text[pos:], "/file") {
		return
	}
	pos += len("/file")
	if pos == len(text) || text[pos] != ' ' && text[pos] != '\t' {
		return
	}
	for pos < len(text) && (text[pos] == ' ' || text[pos] == '\t') {
		pos++
	}
	// Preserve the entire argument, except exact trailing routing mentions.
	// Searching for @ also supports display names containing spaces.
	end := len(strings.TrimRightFunc(text, unicode.IsSpace))
	for end > pos {
		start := strings.LastIndexByte(text[:end], '@')
		if start <= pos {
			break
		}
		prev, _ := utf8.DecodeLastRuneInString(text[:start])
		if !unicode.IsSpace(prev) || mask[start] || mentionEnd(text[:end], start, names) != end {
			break
		}
		end = len(strings.TrimRightFunc(text[:start], unicode.IsSpace))
	}
	for i := pos; i < end; i++ {
		mask[i] = true
	}
}
