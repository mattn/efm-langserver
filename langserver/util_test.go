package langserver

import "testing"

func TestConvertRowColToIndex(t *testing.T) {
	for _, tt := range []struct {
		name string
		text string
		row  int
		col  int
		want int
	}{
		{"ASCII", "abc\ndef", 1, 2, 6},
		{"after a Unicode comment", "// 中文示例\nlet x=1\nlet y=2\n", 1, 4, 12},
		{"after a surrogate pair", "𠮷\nabc", 1, 1, 4},
		{"UTF-16 column", "𠮷abc", 0, 3, 3},
		{"past Unicode line end", "文𠮷\nabc", 0, 9, 3},
		{"before CRLF", "abc\r\ndef", 0, 9, 3},
		{"after CRLF", "é\r\n𠮷\r\nabc", 2, 1, 8},
		{"negative column", "abc\ndef", 1, -1, 4},
		{"past last line", "abc\ndef", 3, 1, 5},
		{"empty document", "", 0, 1, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := convertRowColToIndex(tt.text, tt.row, tt.col); got != tt.want {
				t.Errorf("convertRowColToIndex(%q, %d, %d) = %d, want %d", tt.text, tt.row, tt.col, got, tt.want)
			}
		})
	}
}
