package langserver

import (
	"strings"
	"unicode/utf16"
)

// LSP columns and the charStart and charEnd offsets use UTF-16 code units.
func convertRowColToIndex(s string, row, col int) int {
	index := 0
	for {
		line, rest, found := strings.Cut(s, "\n")
		if row <= 0 || !found {
			// CRLF counts towards the next line's offset, but not this line's columns.
			length := utf16Len(strings.TrimSuffix(line, "\r"))
			return index + min(max(col, 0), length)
		}
		index += utf16Len(line) + 1
		s = rest
		row--
	}
}

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}
