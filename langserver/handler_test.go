package langserver

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sourcegraph/jsonrpc2"
)

func TestLintRequestDebounceKeepsAllURIs(t *testing.T) {
	h := &langHandler{
		lintDebounce: 10 * time.Millisecond,
		request:      make(chan lintRequest),
		pendingLints: make(map[DocumentURI]eventType),
	}

	h.lintRequest("file:///a", eventTypeChange)
	h.lintRequest("file:///b", eventTypeChange)

	got := map[DocumentURI]bool{}
	timeout := time.After(3 * time.Second)
	for len(got) < 2 {
		select {
		case req := <-h.request:
			got[req.URI] = true
		case <-timeout:
			t.Fatalf("timed out waiting for lint requests, got: %v", got)
		}
	}
}

func TestLintConcurrentFileUpdate(t *testing.T) {
	base, _ := os.Getwd()
	file := filepath.Join(base, "foo")
	uri := toURI(file)

	h := &langHandler{
		logger:            log.New(log.Writer(), "", log.LstdFlags),
		rootPath:          base,
		lintDebounce:      100 * time.Millisecond,
		request:           make(chan lintRequest, 10),
		pendingLints:      make(map[DocumentURI]eventType),
		lastPublishedURIs: make(map[string]map[DocumentURI]struct{}),
		configs: map[string][]Language{
			"vim": {
				{
					LintCommand:        `echo ` + file + `:2:No it is normal!`,
					LintIgnoreExitCode: true,
					LintStdin:          true,
				},
			},
		},
		files: map[DocumentURI]*File{
			uri: {
				LanguageID: "vim",
				Text:       "scriptencoding utf-8\nabnormal!\n",
			},
		},
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			_ = h.updateFile(uri, strings.Repeat("x", i%64)+"\n", nil, eventTypeChange)
		}
	}()
	for i := 0; i < 5; i++ {
		if _, err := h.lint(context.Background(), uri, eventTypeChange); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	wg.Wait()
}

func TestUnknownMethods(t *testing.T) {
	h := &langHandler{
		logger: log.New(log.Writer(), "", log.LstdFlags),
	}

	// Unknown notifications must be ignored per the LSP spec.
	if _, err := h.handle(context.Background(), nil, &jsonrpc2.Request{Method: "window/progress", Notif: true}); err != nil {
		t.Fatalf("unknown notification should be ignored but got: %v", err)
	}

	// Unknown requests must still return MethodNotFound.
	_, err := h.handle(context.Background(), nil, &jsonrpc2.Request{Method: "textDocument/rename"})
	var rpcErr *jsonrpc2.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != jsonrpc2.CodeMethodNotFound {
		t.Fatalf("unknown request should return MethodNotFound but got: %v", err)
	}
}

func TestShutdownWithPendingLintDoesNotPanic(t *testing.T) {
	h := &langHandler{
		lintDebounce: 10 * time.Millisecond,
		request:      make(chan lintRequest),
		pendingLints: make(map[DocumentURI]eventType),
	}

	h.lintRequest("file:///a", eventTypeChange)
	h.shutdown()
	// A second shutdown must not panic either.
	h.shutdown()
	// Give the debounce timer a chance to fire; sending on the closed
	// channel would panic and crash the test.
	time.Sleep(50 * time.Millisecond)

	// New lint requests after shutdown must be ignored.
	h.lintRequest("file:///b", eventTypeChange)
	time.Sleep(50 * time.Millisecond)

	if _, ok := <-h.request; ok {
		t.Fatal("no lint request should be sent after shutdown")
	}
}

func TestLintNoLinter(t *testing.T) {
	h := &langHandler{
		logger:  log.New(log.Writer(), "", log.LstdFlags),
		configs: map[string][]Language{},
		files: map[DocumentURI]*File{
			DocumentURI("file:///foo"): {},
		},
	}

	_, err := h.lint(context.Background(), "file:///foo", eventTypeChange)
	if err != nil {
		t.Fatal("Should not be an error if no linters")
	}
}

func TestLintNoFileMatched(t *testing.T) {
	h := &langHandler{
		logger:  log.New(log.Writer(), "", log.LstdFlags),
		configs: map[string][]Language{},
		files: map[DocumentURI]*File{
			DocumentURI("file:///foo"): {},
		},
	}

	_, err := h.lint(context.Background(), "file:///bar", eventTypeChange)
	if err == nil {
		t.Fatal("Should be an error if no linters")
	}
}

func TestLintFileMatched(t *testing.T) {
	base, _ := os.Getwd()
	file := filepath.Join(base, "foo")
	uri := toURI(file)

	h := &langHandler{
		logger:   log.New(log.Writer(), "", log.LstdFlags),
		rootPath: base,
		configs: map[string][]Language{
			"vim": {
				{
					LintCommand:        `echo ` + file + `:2:No it is normal!`,
					LintIgnoreExitCode: true,
					LintStdin:          true,
				},
			},
		},
		files: map[DocumentURI]*File{
			uri: {
				LanguageID: "vim",
				Text:       "scriptencoding utf-8\nabnormal!\n",
			},
		},
	}

	uriToDiag, err := h.lint(context.Background(), uri, eventTypeChange)
	d := uriToDiag[uri]
	if err != nil {
		t.Fatal(err)
	}
	if len(d) != 1 {
		t.Fatal("diagnostics should be only one", d)
	}
	if d[0].Range.Start.Line != 1 {
		t.Fatalf("range.start.line should be %v but got: %v", 1, d[0].Range.Start.Line)
	}
	if d[0].Range.Start.Character != 0 {
		t.Fatalf("range.start.character should be %v but got: %v", 0, d[0].Range.Start.Character)
	}
	if d[0].Severity != 1 {
		t.Fatalf("severity should be %v but got: %v", 0, d[0].Severity)
	}
	if strings.TrimSpace(d[0].Message) != "No it is normal!" {
		t.Fatalf("message should be %q but got: %q", "No it is normal!", strings.TrimSpace(d[0].Message))
	}
}

func TestLintFileMatchedForce(t *testing.T) {
	base, _ := os.Getwd()
	file := filepath.Join(base, "foo")
	uri := toURI(file)

	h := &langHandler{
		logger:   log.New(log.Writer(), "", log.LstdFlags),
		rootPath: base,
		configs: map[string][]Language{
			wildcard: {
				{
					LintCommand:        `echo ` + file + `:2:No it is normal!`,
					LintIgnoreExitCode: true,
					LintStdin:          true,
				},
			},
		},
		files: map[DocumentURI]*File{
			uri: {
				LanguageID: "vim",
				Text:       "scriptencoding utf-8\nabnormal!\n",
			},
		},
	}

	uriToDiag, err := h.lint(context.Background(), uri, eventTypeChange)
	d := uriToDiag[uri]
	if err != nil {
		t.Fatal(err)
	}
	if len(d) != 1 {
		t.Fatal("diagnostics should be only one")
	}
	if d[0].Range.Start.Line != 1 {
		t.Fatalf("range.start.line should be %v but got: %v", 1, d[0].Range.Start.Line)
	}
	if d[0].Range.Start.Character != 0 {
		t.Fatalf("range.start.character should be %v but got: %v", 0, d[0].Range.Start.Character)
	}
	if d[0].Severity != 1 {
		t.Fatalf("severity should be %v but got: %v", 0, d[0].Severity)
	}
	if strings.TrimSpace(d[0].Message) != "No it is normal!" {
		t.Fatalf("message should be %q but got: %q", "No it is normal!", strings.TrimSpace(d[0].Message))
	}
}

// column 0 remains unchanged, regardles of the configured offset
// column 0 indicates a whole line (although for 0-based column linters we can not distinguish between word starting at 0 and the whole line)
func TestLintOffsetColumnsZero(t *testing.T) {
	base, _ := os.Getwd()
	file := filepath.Join(base, "foo")
	uri := toURI(file)

	h := &langHandler{
		logger:   log.New(log.Writer(), "", log.LstdFlags),
		rootPath: base,
		configs: map[string][]Language{
			wildcard: {
				{
					LintCommand:        `echo ` + file + `:2:0:msg`,
					LintFormats:        []string{"%f:%l:%c:%m"},
					LintIgnoreExitCode: true,
					LintStdin:          true,
					LintOffsetColumns:  1,
				},
			},
		},
		files: map[DocumentURI]*File{
			uri: {
				LanguageID: "vim",
				Text:       "scriptencoding utf-8\nabnormal!\n",
			},
		},
	}

	uriToDiag, err := h.lint(context.Background(), uri, eventTypeChange)
	d := uriToDiag[uri]
	if err != nil {
		t.Fatal(err)
	}
	if len(d) != 1 {
		t.Fatal("diagnostics should be only one")
	}
	if d[0].Range.Start.Character != 0 {
		t.Fatalf("range.start.character should be %v but got: %v", 0, d[0].Range.Start.Character)
	}
}

// without column offset, 1-based columns are assumed, which means that we should get 0 for column 1
// as LSP assumes 0-based columns
func TestLintOffsetColumnsNoOffset(t *testing.T) {
	base, _ := os.Getwd()
	file := filepath.Join(base, "foo")
	uri := toURI(file)

	h := &langHandler{
		logger:   log.New(log.Writer(), "", log.LstdFlags),
		rootPath: base,
		configs: map[string][]Language{
			wildcard: {
				{
					LintCommand:        `echo ` + file + `:2:1:msg`,
					LintFormats:        []string{"%f:%l:%c:%m"},
					LintIgnoreExitCode: true,
					LintStdin:          true,
				},
			},
		},
		files: map[DocumentURI]*File{
			uri: {
				LanguageID: "vim",
				Text:       "scriptencoding utf-8\nabnormal!\n",
			},
		},
	}

	uriToDiag, err := h.lint(context.Background(), uri, eventTypeChange)
	d := uriToDiag[uri]
	if err != nil {
		t.Fatal(err)
	}
	if len(d) != 1 {
		t.Fatal("diagnostics should be only one")
	}
	if d[0].Range.Start.Character != 0 {
		t.Fatalf("range.start.character should be %v but got: %v", 0, d[0].Range.Start.Character)
	}
}

// for column 1 with offset we should get column 1 back
// without the offset efm would subtract 1 as it expects 1 based columns
func TestLintOffsetColumnsNonZero(t *testing.T) {
	base, _ := os.Getwd()
	file := filepath.Join(base, "foo")
	uri := toURI(file)

	h := &langHandler{
		logger:   log.New(log.Writer(), "", log.LstdFlags),
		rootPath: base,
		configs: map[string][]Language{
			wildcard: {
				{
					LintCommand:        `echo ` + file + `:2:1:msg`,
					LintFormats:        []string{"%f:%l:%c:%m"},
					LintIgnoreExitCode: true,
					LintStdin:          true,
					LintOffsetColumns:  1,
				},
			},
		},
		files: map[DocumentURI]*File{
			uri: {
				LanguageID: "vim",
				Text:       "scriptencoding utf-8\nabnormal!\n",
			},
		},
	}

	uriToDiag, err := h.lint(context.Background(), uri, eventTypeChange)
	d := uriToDiag[uri]
	if err != nil {
		t.Fatal(err)
	}
	if len(d) != 1 {
		t.Fatal("diagnostics should be only one")
	}
	if d[0].Range.Start.Character != 1 {
		t.Fatalf("range.start.character should be %v but got: %v", 1, d[0].Range.Start.Character)
	}
}

func TestLintEndPositions(t *testing.T) {
	base, _ := os.Getwd()
	file := filepath.Join(base, "foo")
	uri := toURI(file)

	h := &langHandler{
		logger:   log.New(log.Writer(), "", log.LstdFlags),
		rootPath: base,
		configs: map[string][]Language{
			wildcard: {
				{
					LintCommand:        `echo ` + file + `:2:1:3:6:msg`,
					LintFormats:        []string{"%f:%l:%c:%e:%k:%m"},
					LintIgnoreExitCode: true,
					LintStdin:          true,
				},
			},
		},
		files: map[DocumentURI]*File{
			uri: {
				LanguageID: "vim",
				Text:       "scriptencoding utf-8\nabnormal!\nabnormal!\n",
			},
		},
	}

	uriToDiag, err := h.lint(context.Background(), uri, eventTypeChange)
	if err != nil {
		t.Fatal(err)
	}
	d := uriToDiag[uri]
	if len(d) != 1 {
		t.Fatal("diagnostics should be only one")
	}
	if d[0].Range.Start.Line != 1 || d[0].Range.Start.Character != 0 {
		t.Fatalf("range.start should be {1 0} but got: %v", d[0].Range.Start)
	}
	if d[0].Range.End.Line != 2 || d[0].Range.End.Character != 5 {
		t.Fatalf("range.end should be {2 5} but got: %v", d[0].Range.End)
	}
}

func TestLintClientURIEscaping(t *testing.T) {
	base, _ := os.Getwd()
	file := filepath.ToSlash(filepath.Join(base, "[id]", "foo"))

	// Clients may percent-encode URIs differently from toURI (e.g. VSCode
	// sends c%3A for the drive colon); diagnostics must still be published
	// under the URI the client uses. "%6f%6f" decodes to "oo".
	clientURI := DocumentURI(strings.Replace(string(toURI(file)), "foo", "f%6f%6f", 1))

	h := &langHandler{
		logger:   log.New(log.Writer(), "", log.LstdFlags),
		rootPath: base,
		configs: map[string][]Language{
			wildcard: {
				{
					LintCommand:        `echo ` + file + `:2:1:msg`,
					LintFormats:        []string{"%f:%l:%c:%m"},
					LintIgnoreExitCode: true,
					LintStdin:          true,
				},
			},
		},
		files: map[DocumentURI]*File{
			clientURI: {
				LanguageID: "vim",
				Text:       "scriptencoding utf-8\nabnormal!\n",
			},
		},
	}

	uriToDiag, err := h.lint(context.Background(), clientURI, eventTypeChange)
	if err != nil {
		t.Fatal(err)
	}
	d, ok := uriToDiag[clientURI]
	if !ok {
		t.Fatalf("diagnostics should be published with the client's URI %q but got: %v", clientURI, uriToDiag)
	}
	if len(d) != 1 {
		t.Fatalf("diagnostics should be only one but got: %v", d)
	}
}

func TestLintDefaultFormats(t *testing.T) {
	for _, tt := range []struct {
		name   string
		output string
		start  Position
	}{
		{"with column", "stdin:2:3:message", Position{Line: 1, Character: 2}},
		{"without column", "stdin:2:message", Position{Line: 1}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			uri := toURI(filepath.Join(root, "input.txt"))
			h := &langHandler{
				logger:   log.New(log.Writer(), "", log.LstdFlags),
				rootPath: root,
				configs: map[string][]Language{
					"text": {{
						LintCommand:        "echo " + tt.output,
						LintIgnoreExitCode: true,
						LintStdin:          true,
					}},
				},
				files: map[DocumentURI]*File{
					uri: {LanguageID: "text", Text: "first\nsecond\n"},
				},
			}
			byURI, err := h.lint(context.Background(), uri, eventTypeChange)
			if err != nil {
				t.Fatal(err)
			}
			diagnostics := byURI[uri]
			if len(diagnostics) != 1 {
				t.Fatalf("want one diagnostic, got %v", diagnostics)
			}
			diagnostic := diagnostics[0]
			if diagnostic.Range.Start != tt.start || diagnostic.Message != "message" {
				t.Fatalf("want diagnostic at %v with message %q, got %v", tt.start, "message", diagnostic)
			}
		})
	}
}

func TestLintCategoryMap(t *testing.T) {
	base, _ := os.Getwd()
	file := filepath.Join(base, "foo")
	uri := toURI(file)

	mapping := make(map[string]string)
	mapping["R"] = "I" // pylint refactoring to info

	formats := []string{"%f:%l:%c:%t:%m"}

	h := &langHandler{
		logger:   log.New(log.Writer(), "", log.LstdFlags),
		rootPath: base,
		configs: map[string][]Language{
			wildcard: {
				{
					LintCommand:        `echo ` + file + `:2:1:R:No it is normal!`,
					LintIgnoreExitCode: true,
					LintStdin:          true,
					LintFormats:        formats,
					LintCategoryMap:    mapping,
				},
			},
		},
		files: map[DocumentURI]*File{
			uri: {
				LanguageID: "vim",
				Text:       "scriptencoding utf-8\nabnormal!\n",
			},
		},
	}

	uriToDiag, err := h.lint(context.Background(), uri, eventTypeChange)
	d := uriToDiag[uri]
	if err != nil {
		t.Fatal(err)
	}
	if len(d) != 1 {
		t.Fatal("diagnostics should be only one")
	}
	if d[0].Severity != 3 {
		t.Fatalf("Severity should be %v but is: %v", 3, d[0].Severity)
	}
}

func TestLintCategoryMapUnmappedType(t *testing.T) {
	base, _ := os.Getwd()
	file := filepath.Join(base, "foo")
	uri := toURI(file)

	mapping := make(map[string]string)
	mapping["R"] = "I" // pylint refactoring to info

	formats := []string{"%f:%l:%c:%t:%m"}

	h := &langHandler{
		logger:   log.New(log.Writer(), "", log.LstdFlags),
		rootPath: base,
		configs: map[string][]Language{
			wildcard: {
				{
					LintCommand:        `echo ` + file + `:2:1:W:type not in the map`,
					LintIgnoreExitCode: true,
					LintStdin:          true,
					LintFormats:        formats,
					LintCategoryMap:    mapping,
				},
			},
		},
		files: map[DocumentURI]*File{
			uri: {
				LanguageID: "vim",
				Text:       "scriptencoding utf-8\nabnormal!\n",
			},
		},
	}

	uriToDiag, err := h.lint(context.Background(), uri, eventTypeChange)
	if err != nil {
		t.Fatal(err)
	}
	d := uriToDiag[uri]
	if len(d) != 1 {
		t.Fatal("diagnostics should be only one")
	}
	if d[0].Severity != 2 {
		t.Fatalf("Severity should be %v but is: %v", 2, d[0].Severity)
	}
}

// Test if lint is executed if required root markers for the language are missing
func TestLintRequireRootMarker(t *testing.T) {
	base, _ := os.Getwd()
	file := filepath.Join(base, "foo")
	uri := toURI(file)

	h := &langHandler{
		logger:   log.New(log.Writer(), "", log.LstdFlags),
		rootPath: base,
		configs: map[string][]Language{
			"vim": {
				{
					LintCommand:        `echo ` + file + `:2:No it is normal!`,
					LintIgnoreExitCode: true,
					LintStdin:          true,
					RequireMarker:      true,
					RootMarkers:        []string{".vimlintrc"},
				},
			},
		},
		files: map[DocumentURI]*File{
			uri: {
				LanguageID: "vim",
				Text:       "scriptencoding utf-8\nabnormal!\n",
			},
		},
	}

	d, err := h.lint(context.Background(), uri, eventTypeChange)
	if err != nil {
		t.Fatal(err)
	}
	if len(d) != 0 {
		t.Fatal("diagnostics should be zero as we have no root marker for the language but require one", d)
	}
}

func TestLintWorkspaceDiagnosticRange(t *testing.T) {
	root := t.TempDir()
	trigger := toURI(filepath.Join(root, "input.txt"))
	target := toURI(filepath.Join(root, "other.txt"))
	prefix := strings.TrimSuffix(string(target), "other.txt")
	alias := DocumentURI(prefix + "%6fther.txt")
	otherAlias := DocumentURI(prefix + "othe%72.txt")
	for _, tc := range []struct {
		name        string
		triggerText string
		openURI     DocumentURI
		extraURI    DocumentURI
		command     string
		want        int
	}{
		{"short trigger", "x", target, "", "echo other.txt:1:1:open", 2},
		{"long trigger", "unrelated", target, "", "echo other.txt:1:1:open", 2},
		{"escaped URI", "abcdefghijkl", alias, "", "echo other.txt:1:1:open", 2},
		{"exact URI wins", "unrelated", target, alias, "echo other.txt:1:1:open", 2},
		{"conflicting aliases", "unrelated", alias, otherAlias, "echo other.txt:1:1:open", 0},
		{"closed target", "unrelated", "", "", "echo other.txt:1:1:closed", 0},
		{"whole line", "unrelated", target, "", "echo other.txt:1:0:whole", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &langHandler{
				logger:   log.Default(),
				rootPath: root,
				configs: map[string][]Language{
					"text": {{
						LintCommand:        tc.command,
						LintWorkspace:      true,
						LintIgnoreExitCode: true,
					}},
				},
				files: map[DocumentURI]*File{
					trigger: {LanguageID: "text", Text: tc.triggerText},
				},
				lastPublishedURIs: make(map[string]map[DocumentURI]struct{}),
			}
			if tc.openURI != "" {
				h.files[tc.openURI] = &File{LanguageID: "text", Text: "ab cd"}
			}
			if tc.extraURI != "" {
				h.files[tc.extraURI] = &File{LanguageID: "text", Text: "different"}
			}
			d, err := h.lint(context.Background(), trigger, eventTypeChange)
			if err != nil {
				t.Fatal(err)
			}
			if len(d[target]) != 1 {
				t.Fatalf("expected one diagnostic for %s, got %v", target, d)
			}
			if got := d[target][0].Range.End.Character; got != tc.want {
				t.Errorf("end column = %d, want %d", got, tc.want)
			}
			h.configs["text"][0].LintWorkspace = false
			d, err = h.lint(context.Background(), trigger, eventTypeChange)
			if err != nil {
				t.Fatal(err)
			}
			if len(d[target]) != 0 {
				t.Errorf("unexpected diagnostic with workspace linting disabled: %v", d[target])
			}
		})
	}
}

// Test if lint can return diagnostics for multiple files
func TestLintMultipleFiles(t *testing.T) {
	base, _ := os.Getwd()
	file := filepath.Join(base, "foo")
	file2 := filepath.Join(base, "bar")
	uri := toURI(file)
	uri2 := toURI(file2)

	h := &langHandler{
		logger:   log.New(log.Writer(), "", log.LstdFlags),
		rootPath: base,
		configs: map[string][]Language{
			"vim": {
				{
					LintCommand:        `echo ` + file + `:2:1:First file! && echo ` + file2 + `:1:2:Second file!`,
					LintFormats:        []string{"%f:%l:%c:%m"},
					LintIgnoreExitCode: true,
					LintWorkspace:      true,
				},
			},
		},
		files: map[DocumentURI]*File{
			uri: {
				LanguageID: "vim",
				Text:       "scriptencoding utf-8\nabnormal!\n",
			},
			uri2: {
				LanguageID: "vim",
				Text:       "scriptencoding utf-8\nabnormal!\n",
			},
		},
		lastPublishedURIs: make(map[string]map[DocumentURI]struct{}),
	}

	d, err := h.lint(context.Background(), uri, eventTypeChange)
	if err != nil {
		t.Fatal(err)
	}
	if len(d) != 2 {
		t.Fatalf("diagnostics should be two, but got %#v", d)
	}
	if d[uri][0].Range.Start.Character != 0 {
		t.Fatalf("first range.start.character should be %v but got: %v", 0, d[uri][0].Range.Start.Character)
	}
	if d[uri][0].Range.Start.Line != 1 {
		t.Fatalf("first range.start.line should be %v but got: %v", 1, d[uri][0].Range.Start.Line)
	}
	if d[uri2][0].Range.Start.Character != 1 {
		t.Fatalf("second range.start.character should be %v but got: %v", 1, d[uri2][0].Range.Start.Character)
	}
	if d[uri2][0].Range.Start.Line != 0 {
		t.Fatalf("second range.start.line should be %v but got: %v", 0, d[uri2][0].Range.Start.Line)
	}

	h.configs["vim"][0].LintCommand = `echo ` + file + `:2:1:First file only!`
	d, err = h.lint(context.Background(), uri, eventTypeChange)
	if err != nil {
		t.Fatal(err)
	}
	if len(d) != 2 {
		t.Fatalf("diagnostics should be two, but got %#v", d)
	}
	if d[uri][0].Range.Start.Character != 0 {
		t.Fatalf("first range.start.character should be %v but got: %v", 0, d[uri][0].Range.Start.Character)
	}
	if d[uri][0].Range.Start.Line != 1 {
		t.Fatalf("first range.start.line should be %v but got: %v", 1, d[uri][0].Range.Start.Line)
	}
	if len(d[uri2]) != 0 {
		t.Fatalf("second diagnostics should be empty but got: %v", d[uri2])
	}
}

// Test if lint can return diagnostics for multiple files even when cancelled
func TestLintMultipleFilesWithCancel(t *testing.T) {
	base, _ := os.Getwd()
	file := filepath.Join(base, "foo")
	file2 := filepath.Join(base, "bar")
	uri := toURI(file)
	uri2 := toURI(file2)

	h := &langHandler{
		logger:   log.New(log.Writer(), "", log.LstdFlags),
		rootPath: base,
		configs: map[string][]Language{
			"vim": {
				{
					LintCommand:        `echo ` + file + `:2:1:First file! && echo ` + file2 + `:1:2:Second file! && echo ` + file2 + `:Empty l and c!`,
					LintFormats:        []string{"%f:%l:%c:%m", "%f:%m"},
					LintIgnoreExitCode: true,
					LintWorkspace:      true,
				},
			},
		},
		files: map[DocumentURI]*File{
			uri: {
				LanguageID: "vim",
				Text:       "scriptencoding utf-8\nabnormal!\n",
			},
			uri2: {
				LanguageID: "vim",
				Text:       "scriptencoding utf-8\nabnormal!\n",
			},
		},
		lastPublishedURIs: make(map[string]map[DocumentURI]struct{}),
	}

	d, err := h.lint(context.Background(), uri, eventTypeChange)
	if err != nil {
		t.Fatal(err)
	}
	if len(d) != 2 {
		t.Fatalf("diagnostics should be two, but got %#v", d)
	}
	if d[uri][0].Range.Start.Character != 0 {
		t.Fatalf("first range.start.character should be %v but got: %v", 0, d[uri][0].Range.Start.Character)
	}
	if d[uri][0].Range.Start.Line != 1 {
		t.Fatalf("first range.start.line should be %v but got: %v", 1, d[uri][0].Range.Start.Line)
	}
	if d[uri2][0].Range.Start.Character != 1 {
		t.Fatalf("second range.start.character should be %v but got: %v", 1, d[uri2][0].Range.Start.Character)
	}
	if d[uri2][0].Range.Start.Line != 0 {
		t.Fatalf("second range.start.line should be %v but got: %v", 0, d[uri2][0].Range.Start.Line)
	}
	if d[uri2][1].Range.Start.Character != 0 {
		t.Fatalf("second range.start.character should be %v but got: %v", 0, d[uri2][1].Range.Start.Character)
	}
	if d[uri2][1].Range.Start.Line != 0 {
		t.Fatalf("second range.start.line should be %v but got: %v", 0, d[uri2][1].Range.Start.Line)
	}

	startedFlagPath := "already-started"
	defer os.Remove(startedFlagPath)
	// Emulate heavy job
	h.configs["vim"][0].LintCommand = `touch ` + startedFlagPath + ` && sleep 1000000 && echo ` + file + `:2:1:First file only!`
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		h.lint(ctx, uri, eventTypeChange)
	}()
	for true {
		if _, err := os.Stat(startedFlagPath); errors.Is(err, os.ErrNotExist) {
			time.Sleep(50 * time.Microsecond)
			continue
		}
		break
	}
	cancel()
	h.configs["vim"][0].LintCommand = `echo ` + file + `:2:1:First file only!`
	d, err = h.lint(context.Background(), uri, eventTypeChange)
	if err != nil {
		t.Fatal(err)
	}
	if len(d) != 2 {
		t.Fatalf("diagnostics should be two, but got %#v", d)
	}
	if d[uri][0].Range.Start.Character != 0 {
		t.Fatalf("first range.start.character should be %v but got: %v", 0, d[uri][0].Range.Start.Character)
	}
	if d[uri][0].Range.Start.Line != 1 {
		t.Fatalf("first range.start.line should be %v but got: %v", 1, d[uri][0].Range.Start.Line)
	}
	if len(d[uri2]) != 0 {
		t.Fatalf("second diagnostics should be empty but got: %v", d[uri2])
	}
}

func TestLintNoDiagnostics(t *testing.T) {
	base, _ := os.Getwd()
	file := filepath.Join(base, "foo")
	uri := toURI(file)

	h := &langHandler{
		logger:   log.New(log.Writer(), "", log.LstdFlags),
		rootPath: base,
		configs: map[string][]Language{
			"vim": {
				{
					LintCommand:        "echo ",
					LintIgnoreExitCode: true,
					LintStdin:          true,
				},
			},
		},
		files: map[DocumentURI]*File{
			uri: {
				LanguageID: "vim",
				Text:       "scriptencoding utf-8\nabnormal!\n",
			},
		},
	}

	uriToDiag, err := h.lint(context.Background(), uri, eventTypeChange)
	if err != nil {
		t.Fatal(err)
	}
	d, ok := uriToDiag[uri]
	if !ok {
		t.Fatal("didn't get any diagnostics")
	}
	if len(d) != 0 {
		t.Fatal("diagnostics should be an empty list", d)
	}
}

func TestLintOnSave(t *testing.T) {
	base, _ := os.Getwd()
	file := filepath.Join(base, "foo")
	uri := toURI(file)

	h := &langHandler{
		logger:   log.New(log.Writer(), "", log.LstdFlags),
		rootPath: base,
		configs: map[string][]Language{
			"vim": {
				{
					LintCommand:        `echo ` + file + `:2:No it is normal!`,
					LintIgnoreExitCode: true,
					LintStdin:          true,
					LintOnSave:         true,
				},
			},
		},
		files: map[DocumentURI]*File{
			uri: {
				LanguageID: "vim",
				Text:       "scriptencoding utf-8\nabnormal!\n",
			},
		},
	}

	uriToDiag, err := h.lint(context.Background(), uri, eventTypeChange)
	if err != nil {
		t.Fatal(err)
	}
	d := uriToDiag[uri]
	if len(d) != 0 {
		t.Fatal("diagnostics should be empty", d)
	}

	uriToDiag, err = h.lint(context.Background(), uri, eventTypeSave)
	if err != nil {
		t.Fatal(err)
	}
	d = uriToDiag[uri]
	if len(d) != 1 {
		t.Fatal("diagnostics should be only one", d)
	}
	if d[0].Range.Start.Line != 1 {
		t.Fatalf("range.start.line should be %v but got: %v", 1, d[0].Range.Start.Line)
	}
	if d[0].Range.Start.Character != 0 {
		t.Fatalf("range.start.character should be %v but got: %v", 0, d[0].Range.Start.Character)
	}
	if d[0].Severity != 1 {
		t.Fatalf("severity should be %v but got: %v", 0, d[0].Severity)
	}
	if strings.TrimSpace(d[0].Message) != "No it is normal!" {
		t.Fatalf("message should be %q but got: %q", "No it is normal!", strings.TrimSpace(d[0].Message))
	}
}

func TestHover(t *testing.T) {
	base, _ := os.Getwd()
	file := filepath.Join(base, "foo")
	uri := toURI(file)

	text := "test_test-test.test"
	for scenario, config := range map[string]struct {
		text       string
		position   Position
		hoverChars string
		expected   string
	}{
		"_ is default": {
			text,
			Position{
				Line:      0,
				Character: 0,
			},
			"_",
			"test_test",
		},
		"with -": {
			text,
			Position{
				Line:      0,
				Character: 0,
			},
			"_-",
			"test_test-test",
		},
		"with - and .": {
			text,
			Position{
				Line:      0,
				Character: 0,
			},
			"_-.",
			"test_test-test.test",
		},
		"inner position": {
			text,
			Position{
				Line:      0,
				Character: 4,
			},
			"_-.",
			"test_test-test.test",
		},
	} {
		h := &langHandler{
			logger:   log.New(log.Writer(), "", log.LstdFlags),
			rootPath: base,
			configs: map[string][]Language{
				"vim": {
					{
						HoverCommand: "echo ${INPUT}",
						HoverChars:   config.hoverChars,
					},
				},
			},
			files: map[DocumentURI]*File{
				uri: {
					LanguageID: "vim",
					Text:       config.text,
				},
			},
		}
		t.Run(scenario, func(t *testing.T) {
			hover, err := h.hover(uri, &HoverParams{
				TextDocumentPositionParams{
					TextDocument: TextDocumentIdentifier{uri},
					Position:     config.position,
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			content := hover.Contents.(MarkupContent).Value
			if content != config.expected {
				t.Fatal("invalid hover contents:", content+",", "exptected:", config.expected)
			}
		})
	}
}
