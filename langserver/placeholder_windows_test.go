package langserver

import "testing"

func TestPlaceholdersAreSubstitutedOnWindows(t *testing.T) {
	file := filePlaceholders("c:/x (y)/a.txt", `c:\x (y)`)
	word := []placeholder{{"INPUT", "f(x)"}}
	for _, tt := range []struct {
		command      string
		placeholders []placeholder
		want         string
	}{
		{"lint" + inputArgument, file, `lint c:/x \(y\)/a.txt`},
		{"lint ${FILENAME} ${ROOT} ${FILEEXT}", file, `lint c:\x \(y\)\a.txt c:\x \(y\) txt`},
		{"hover ${INPUT}", word, "hover f(x)"},
	} {
		got, env := expandPlaceholders(tt.command, tt.placeholders)
		if got != tt.want || env != nil {
			t.Errorf("%s became %q with %q, want %q", tt.command, got, env, tt.want)
		}
	}
	if got := removeUnfilledPlaceholders("fmt ${--a:b} ${EFM_X}"); got != "fmt  " {
		t.Errorf("got %q", got)
	}
}
