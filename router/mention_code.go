package router

import "strings"

// mentionCodeMask identifies protected block code first, then pairs inline
// delimiters within each paragraph. Inline code cannot cross a blank line or
// consume delimiters belonging to a separate code block.
func mentionCodeMask(text string) []bool {
	mask := make([]bool, len(text))
	paragraph := 0
	fenceByte := byte(0)
	fenceRun := 0
	fenceDepth := 0
	previousDepth := 0
	indented := false
	previousBlank := true
	protect := func(start, end int) {
		for i := start; i < end; i++ {
			mask[i] = true
		}
	}
	for start := 0; start < len(text); {
		end := start
		for end < len(text) && text[end] != '\n' {
			end++
		}
		next := end
		if next < len(text) {
			next++
		}
		content, depth := codeContainerStart(text, start, end)
		if depth != previousDepth {
			maskInlineCode(text, mask, paragraph, start)
			paragraph = start
			indented = false
			previousBlank = true
		}
		previousDepth = depth
		if fenceRun > 0 && depth != fenceDepth {
			fenceRun = 0
		}
		pos := content
		for pos < end && text[pos] == ' ' {
			pos++
		}
		blank := strings.Trim(text[content:end], " \t\r") == ""
		run := 0
		if pos < end && (text[pos] == '`' || text[pos] == '~') {
			for pos+run < end && text[pos+run] == text[pos] {
				run++
			}
		}
		block := fenceRun > 0
		if block {
			if run >= fenceRun && text[pos] == fenceByte && pos-content <= 3 && fenceLineEnd(text, pos+run) {
				fenceRun = 0
			}
		} else if (pos-content >= 4 || pos < end && text[pos] == '\t') && (previousBlank || indented) {
			block, indented = true, true
		} else if run >= 3 && pos-content <= 3 && (text[pos] == '~' || !strings.ContainsRune(text[pos+run:end], '`')) {
			block = true
			fenceByte, fenceRun = text[pos], run
			fenceDepth = depth
			indented = false
		} else if !blank {
			indented = false
		}
		if block || blank {
			maskInlineCode(text, mask, paragraph, start)
			if block {
				protect(start, next)
			}
			paragraph = next
		}
		previousBlank = blank
		start = next
	}
	maskInlineCode(text, mask, paragraph, len(text))
	return mask
}

func maskInlineCode(text string, mask []bool, start, end int) {
	// Index exact runs once so unmatched opening delimiters remain literal
	// without repeatedly searching the remainder of the paragraph.
	last := make(map[int]int)
	for i := start; i < end; {
		if text[i] != '`' {
			i++
			continue
		}
		j := i + 1
		for j < end && text[j] == '`' {
			j++
		}
		last[j-i] = i
		i = j
	}
	opening, openingRun := -1, 0
	for i := start; i < end; {
		if text[i] != '`' {
			i++
			continue
		}
		j := i + 1
		for j < end && text[j] == '`' {
			j++
		}
		run := j - i
		if opening >= 0 {
			if run == openingRun {
				for k := opening; k < j; k++ {
					mask[k] = true
				}
				opening = -1
			}
		} else if !escapedDelimiter(text, i) && last[run] > i {
			opening, openingRun = i, run
		}
		i = j
	}
}

// Skip blockquote container markers before measuring code indentation.
func codeContainerStart(text string, start, end int) (int, int) {
	content, depth := start, 0
	for {
		pos := content
		for pos < end && pos-content < 3 && text[pos] == ' ' {
			pos++
		}
		if pos >= end || text[pos] != '>' {
			return content, depth
		}
		content = pos + 1
		if content < end && text[content] == ' ' {
			content++
		}
		depth++
	}
}
