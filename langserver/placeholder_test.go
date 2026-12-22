//go:build unix

package langserver

import (
	"context"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// hostileName is a valid filename that breaks when the shell parses it.
const hostileName = "a (b) 'c' \"d\" $HOME `touch pwned`;touch pwned;[e]*\\.txt"

func newPlaceholderHandler(t *testing.T, lang Language) (*langHandler, string, DocumentURI) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "root (x) y")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	fname := filepath.Join(dir, hostileName)
	if err := os.WriteFile(fname, []byte("content\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := os.Stat(filepath.Join(dir, "pwned")); err == nil {
			t.Error("the filename was run as a command")
		}
	})
	uri := toURI(fname)
	return &langHandler{
		logger:            log.New(io.Discard, "", 0),
		rootPath:          dir,
		configs:           map[string][]Language{"vim": {lang}},
		files:             map[DocumentURI]*File{uri: {LanguageID: "vim", Text: "content\n"}},
		lastPublishedURIs: make(map[string]map[DocumentURI]struct{}),
	}, fname, uri
}

func TestReferPlaceholders(t *testing.T) {
	const value = `/x (y)/a 'b' "c" $HOME;d.txt`
	for _, tt := range []struct{ name, command, want string }{
		{"double quotes", `printf %s "${INPUT}"`, value},
		{"part of a word", `printf %s "--file=${INPUT}.bak"`, "--file=" + value + ".bak"},
		{"single quotes", `printf %s '${INPUT}'`, value},
		{"part of single quotes", `printf %s '--file=${INPUT}.bak'`, "--file=" + value + ".bak"},
		{"single quotes in double quotes", `printf %s "it's '${INPUT}'"`, "it's '" + value + "'"},
		{"after an escaped quote", `printf %s \'"${INPUT}"`, "'" + value},
		{"after an escaped quote in double quotes", `printf %s "\"${INPUT}"`, `"` + value},
		{"after a comment", "# don't\nprintf %s \"${INPUT}\"", value},
		{"after a # that is no comment", `printf %s a#'b'"${INPUT}"`, "a#b" + value},
		{"extension", `printf %s ${FILEEXT}`, "txt"},
		{"root", `printf %s "${ROOT}"`, "/x (y)"},
		{"filename", `printf %s "${FILENAME}"`, value},
		{"other variables", `V=1; printf %s "${V}${INPUTS}"`, "1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			command, env := expandPlaceholders(tt.command, filePlaceholders(value, "/x (y)"))
			cmd := exec.Command("sh", "-c", command)
			cmd.Env = commandEnv(nil, env)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%s: %v: %s", command, err, out)
			}
			if string(out) != tt.want {
				t.Errorf("%s printed %q, want %q", command, out, tt.want)
			}
		})
	}
}

// An unquoted ${INPUT} worked for a path with brackets but no spaces, and
// existing configurations rely on it.
func TestUnquotedPlaceholderWithBrackets(t *testing.T) {
	command, env := expandPlaceholders("printf %s ${INPUT}", filePlaceholders("/x/(group)/[id].tsx", "/x"))
	cmd := exec.Command("sh", "-c", command)
	cmd.Env = commandEnv(nil, env)
	out, err := cmd.CombinedOutput()
	if err != nil || string(out) != "/x/(group)/[id].tsx" {
		t.Errorf("printed %q, %v", out, err)
	}
}

func TestPlaceholderKeepsUserEnv(t *testing.T) {
	command, env := expandPlaceholders(`printf %s "$INPUT $ROOT ${INPUT}"`, filePlaceholders("/a.txt", "/"))
	cmd := exec.Command("sh", "-c", command)
	cmd.Env = commandEnv([]string{"INPUT=in", "ROOT=root"}, env)
	out, err := cmd.CombinedOutput()
	if err != nil || string(out) != "in root /a.txt" {
		t.Errorf("printed %q, %v", out, err)
	}
}

func TestLintHostileFilename(t *testing.T) {
	for _, command := range []string{
		`cat`, // the filename is appended
		`cat "${INPUT}"`,
		`cat '${INPUT}'`,
		`cd "${ROOT}" && cat "${INPUT}"`,
	} {
		t.Run(command, func(t *testing.T) {
			h, _, uri := newPlaceholderHandler(t, Language{
				LintCommand:        command,
				LintIgnoreExitCode: true,
				LintFormats:        []string{"%m"},
			})
			d, err := h.lint(context.Background(), uri, eventTypeChange)
			if err != nil {
				t.Fatal(err)
			}
			if len(d[uri]) != 1 || d[uri][0].Message != "content" {
				t.Errorf("diagnostics = %+v", d[uri])
			}
		})
	}
}

func TestFormatHostileFilename(t *testing.T) {
	h, fname, uri := newPlaceholderHandler(t, Language{
		FormatCommand: `printf '%s|' "${INPUT}" ${--tab:tabSize} ${--no:missing}`,
		FormatStdin:   true,
	})
	edits, err := h.rangeFormatting(uri, Range{Position{-1, -1}, Position{-1, -1}}, FormattingOptions{"tabSize": 4})
	if err != nil {
		t.Fatal(err)
	}
	got := ""
	for _, e := range edits {
		got += e.NewText
	}
	if want := fname + "|--tab|4|"; got != want && got != want+"\n" {
		t.Errorf("formatted = %q, want %q", got, want)
	}
}

func TestCompletionHostileFilename(t *testing.T) {
	h, fname, uri := newPlaceholderHandler(t, Language{CompletionCommand: `printf '%s\n' "${INPUT}"`})
	items, err := h.completion(uri, &CompletionParams{})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) == 0 || items[0].Label != fname {
		t.Errorf("items = %+v, want %q", items, fname)
	}
}

func TestSymbolHostileFilename(t *testing.T) {
	h, _, uri := newPlaceholderHandler(t, Language{
		SymbolCommand: `cat "${INPUT}" && echo "-:1:1:function!name"`,
		SymbolStdin:   true,
		SymbolFormats: []string{"%f:%l:%c:%m"},
	})
	symbols, err := h.symbol(uri)
	if err != nil {
		t.Fatal(err)
	}
	if len(symbols) != 1 {
		t.Errorf("symbols = %+v", symbols)
	}
}

func TestExecuteCommandHostileFilename(t *testing.T) {
	h, fname, uri := newPlaceholderHandler(t, Language{})
	h.commands = []Command{{
		Command:   `printf '%s|' "${INPUT}" "$0" > out`,
		Arguments: []any{"${INPUT}"},
	}}
	if _, err := h.executeCommand(&ExecuteCommandParams{
		Command:   "efm-langserver\t" + h.commands[0].Command + "\t" + string(uri),
		Arguments: []any{string(uri)},
	}); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(filepath.Join(h.rootPath, "out"))
	if err != nil {
		t.Fatal(err)
	}
	if want := fname + "|" + fname + "|"; string(out) != want {
		t.Errorf("got %q, want %q", out, want)
	}
}
