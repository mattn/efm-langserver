package langserver

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/reviewdog/errorformat"
	"github.com/sourcegraph/jsonrpc2"

	"github.com/mattn/go-unicodeclass"
)

type eventType int

const (
	eventTypeChange eventType = iota
	eventTypeSave
	eventTypeOpen
)

type lintRequest struct {
	URI       DocumentURI
	EventType eventType
}

// Config is
type Config struct {
	Version        int                    `yaml:"version"`
	LogFile        string                 `yaml:"log-file"`
	LogLevel       int                    `yaml:"log-level"       json:"logLevel"`
	Commands       *[]Command             `yaml:"commands"        json:"commands"`
	Languages      *map[string][]Language `yaml:"languages"       json:"languages"`
	RootMarkers    *[]string              `yaml:"root-markers"    json:"rootMarkers"`
	TriggerChars   []string               `yaml:"trigger-chars"   json:"triggerChars"`
	LintDebounce   Duration               `yaml:"lint-debounce"   json:"lintDebounce"`
	FormatDebounce Duration               `yaml:"format-debounce" json:"formatDebounce"`

	// Toggle support for "go to definition" requests.
	ProvideDefinition bool `yaml:"provide-definition"`

	Filename string      `yaml:"-"`
	Logger   *log.Logger `yaml:"-"`
}

// Config1 is
type Config1 struct {
	Version   int                 `yaml:"version"`
	Logger    *log.Logger         `yaml:"-"`
	Commands  []Command           `yaml:"commands"`
	Languages map[string]Language `yaml:"languages"`
}

// Language is
type Language struct {
	Prefix               string            `yaml:"prefix" json:"prefix"`
	LintFormats          []string          `yaml:"lint-formats" json:"lintFormats"`
	LintStdin            bool              `yaml:"lint-stdin" json:"lintStdin"`
	LintOffset           int               `yaml:"lint-offset" json:"lintOffset"`
	LintOffsetColumns    int               `yaml:"lint-offset-columns" json:"lintOffsetColumns"`
	LintCommand          string            `yaml:"lint-command" json:"lintCommand"`
	LintIgnoreExitCode   bool              `yaml:"lint-ignore-exit-code" json:"lintIgnoreExitCode"`
	LintCategoryMap      map[string]string `yaml:"lint-category-map" json:"lintCategoryMap"`
	LintSource           string            `yaml:"lint-source" json:"lintSource"`
	LintSeverity         int               `yaml:"lint-severity" json:"lintSeverity"`
	LintWorkspace        bool              `yaml:"lint-workspace" json:"lintWorkspace"`
	LintAfterOpen        bool              `yaml:"lint-after-open" json:"lintAfterOpen"`
	LintOnSave           bool              `yaml:"lint-on-save" json:"lintOnSave"`
	FormatCommand        string            `yaml:"format-command" json:"formatCommand"`
	FormatCanRange       bool              `yaml:"format-can-range" json:"formatCanRange"`
	FormatIgnoreExitCode bool              `yaml:"format-ignore-exit-code" json:"formatIgnoreExitCode"`
	FormatStdin          bool              `yaml:"format-stdin" json:"formatStdin"`
	SymbolCommand        string            `yaml:"symbol-command" json:"symbolCommand"`
	SymbolStdin          bool              `yaml:"symbol-stdin" json:"symbolStdin"`
	SymbolFormats        []string          `yaml:"symbol-formats" json:"symbolFormats"`
	CompletionCommand    string            `yaml:"completion-command" json:"completionCommand"`
	CompletionStdin      bool              `yaml:"completion-stdin" json:"completionStdin"`
	HoverCommand         string            `yaml:"hover-command" json:"hoverCommand"`
	HoverStdin           bool              `yaml:"hover-stdin" json:"hoverStdin"`
	HoverType            string            `yaml:"hover-type" json:"hoverType"`
	HoverChars           string            `yaml:"hover-chars" json:"hoverChars"`
	Env                  []string          `yaml:"env" json:"env"`
	RootMarkers          []string          `yaml:"root-markers" json:"rootMarkers"`
	RequireMarker        bool              `yaml:"require-marker" json:"requireMarker"`
	Commands             []Command         `yaml:"commands" json:"commands"`
}

// NewHandler create JSON-RPC handler for this language server.
func NewHandler(config *Config) jsonrpc2.Handler {
	if config.Logger == nil {
		config.Logger = log.New(os.Stderr, "", log.LstdFlags)
	}

	handler := &langHandler{
		loglevel:          config.LogLevel,
		logger:            config.Logger,
		commands:          *config.Commands,
		configs:           *config.Languages,
		provideDefinition: config.ProvideDefinition,
		files:             make(map[DocumentURI]*File),
		request:           make(chan lintRequest),
		lintDebounce:      time.Duration(config.LintDebounce),
		lintTimer:         nil,
		pendingLints:      make(map[DocumentURI]eventType),

		formatDebounce: time.Duration(config.FormatDebounce),
		formatTimer:    nil,
		conn:           nil,
		filename:       config.Filename,
		rootMarkers:    *config.RootMarkers,
		triggerChars:   config.TriggerChars,

		lastPublishedURIs: make(map[string]map[DocumentURI]struct{}),
	}
	go handler.linter()
	return jsonrpc2.HandlerWithError(handler.handle)
}

type langHandler struct {
	mu                sync.Mutex
	loglevel          int
	logger            *log.Logger
	commands          []Command
	configs           map[string][]Language
	provideDefinition bool
	files             map[DocumentURI]*File
	request           chan lintRequest
	lintDebounce      time.Duration
	lintTimer         *time.Timer
	pendingLints      map[DocumentURI]eventType
	isShutdown        bool
	formatDebounce    time.Duration
	formatTimer       *time.Timer
	conn              *jsonrpc2.Conn
	rootPath          string
	filename          string
	folders           []string
	rootMarkers       []string
	triggerChars      []string

	// lastPublishedURIs is mapping from LanguageID string to mapping of
	// whether diagnostics are published in a DocumentURI or not.
	lastPublishedURIs map[string]map[DocumentURI]struct{}
}

// File is
type File struct {
	LanguageID string
	Text       string
	Version    int
}

// WordAt is
func (f *File) WordAt(pos Position) string {
	lines := strings.Split(f.Text, "\n")
	if pos.Line < 0 || pos.Line >= len(lines) {
		return ""
	}
	chars := utf16.Encode([]rune(lines[pos.Line]))
	if pos.Character < 0 || pos.Character > len(chars) {
		return ""
	}
	prevPos := 0
	currPos := -1
	prevCls := unicodeclass.Invalid
	for i, char := range chars {
		currCls := unicodeclass.Is(rune(char))
		if currCls != prevCls {
			if i <= pos.Character {
				prevPos = i
			} else {
				if char == '_' {
					continue
				}
				currPos = i
				break
			}
		}
		prevCls = currCls
	}
	if currPos == -1 {
		currPos = len(chars)
	}
	return string(utf16.Decode(chars[prevPos:currPos]))
}

func isWindowsDrivePath(path string) bool {
	if len(path) < 4 {
		return false
	}
	return unicode.IsLetter(rune(path[0])) && path[1] == ':'
}

func isWindowsDriveURI(uri string) bool {
	if len(uri) < 4 {
		return false
	}
	return uri[0] == '/' && unicode.IsLetter(rune(uri[1])) && uri[2] == ':'
}

func fromURI(uri DocumentURI) (string, error) {
	u, err := url.ParseRequestURI(string(uri))
	if err != nil {
		return "", err
	}
	if u.Scheme != "file" {
		return "", fmt.Errorf("only file URIs are supported, got %v", u.Scheme)
	}
	if isWindowsDriveURI(u.Path) {
		u.Path = u.Path[1:]
	}
	return u.Path, nil
}

func toURI(path string) DocumentURI {
	if isWindowsDrivePath(path) {
		path = "/" + path
	}
	return DocumentURI((&url.URL{
		Scheme: "file",
		Path:   filepath.ToSlash(path),
	}).String())
}

func (h *langHandler) lintRequest(uri DocumentURI, event eventType) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.isShutdown {
		return
	}
	h.pendingLints[uri] = event
	if h.lintTimer != nil {
		h.lintTimer.Reset(h.lintDebounce)
		return
	}
	h.lintTimer = time.AfterFunc(h.lintDebounce, func() {
		// Sending while holding the lock serializes this callback with
		// shutdown(), which closes h.request under the same lock.
		h.mu.Lock()
		defer h.mu.Unlock()
		h.lintTimer = nil
		if h.isShutdown {
			return
		}
		for pendingURI, pendingEventType := range h.pendingLints {
			h.request <- lintRequest{URI: pendingURI, EventType: pendingEventType}
		}
		h.pendingLints = make(map[DocumentURI]eventType)
	})
}

func (h *langHandler) logMessage(typ MessageType, message string) {
	h.conn.Notify(
		context.Background(),
		"window/logMessage",
		&LogMessageParams{
			Type:    typ,
			Message: message,
		})
}

func (h *langHandler) linter() {
	running := make(map[DocumentURI]context.CancelFunc)

	for {
		lintReq, ok := <-h.request
		if !ok {
			break
		}

		cancel, ok := running[lintReq.URI]
		if ok {
			cancel()
		}

		ctx, cancel := context.WithCancel(context.Background())
		running[lintReq.URI] = cancel

		go func() {
			uriToDiagnostics, err := h.lint(ctx, lintReq.URI, lintReq.EventType)
			if err != nil {
				h.mu.Lock()
				logger := h.logger
				h.mu.Unlock()
				logger.Println(err)
				return
			}

			for diagURI, diagnostics := range uriToDiagnostics {
				if diagURI == "file:" {
					diagURI = lintReq.URI
				}
				version := 0
				h.mu.Lock()
				if f, ok := h.files[lintReq.URI]; ok {
					version = f.Version
				}
				h.mu.Unlock()
				h.conn.Notify(
					ctx,
					"textDocument/publishDiagnostics",
					&PublishDiagnosticsParams{
						URI:         diagURI,
						Diagnostics: diagnostics,
						Version:     version,
					})
			}
		}()
	}
}

func matchRootPath(fname string, markers []string) string {
	dir := filepath.Dir(filepath.Clean(fname))
	var prev string
	for dir != prev {
		files, _ := os.ReadDir(dir)
		for _, file := range files {
			name := file.Name()
			isDir := file.IsDir()
			for _, marker := range markers {
				if strings.HasSuffix(marker, "/") {
					if !isDir {
						continue
					}
					marker = strings.TrimRight(marker, "/")
					if ok, _ := filepath.Match(marker, name); ok {
						return dir
					}
				} else {
					if isDir {
						continue
					}
					if ok, _ := filepath.Match(marker, name); ok {
						return dir
					}
				}
			}
		}
		prev = dir
		dir = filepath.Dir(dir)
	}

	return ""
}

func (h *langHandler) findRootPath(fname string, lang Language) string {
	if dir := matchRootPath(fname, lang.RootMarkers); dir != "" {
		return dir
	}
	h.mu.Lock()
	rootMarkers := h.rootMarkers
	folders := append([]string{}, h.folders...)
	rootPath := h.rootPath
	h.mu.Unlock()
	if dir := matchRootPath(fname, rootMarkers); dir != "" {
		return dir
	}

	for _, folder := range folders {
		if len(fname) > len(folder) && strings.EqualFold(fname[:len(folder)], folder) {
			return folder
		}
	}

	return rootPath
}

func isFilename(s string) bool {
	switch s {
	case "stdin", "-", "<text>", "<stdin>":
		return true
	default:
		return false
	}
}

const isWindows = runtime.GOOS == "windows"

func lintPathKey(path string) string {
	if isWindows {
		return strings.ToLower(path)
	}
	return path
}

// The client may escape paths differently from the URIs in linter output.
// Only use a decoded path if all matching buffers agree on its text.
func snapshotLintFiles(files map[DocumentURI]*File) (map[DocumentURI]*File, map[string]*File) {
	byURI := make(map[DocumentURI]*File, len(files))
	byPath := make(map[string]*File, len(files))
	for uri, f := range files {
		snapshot := *f
		byURI[uri] = &snapshot
		path, err := fromURI(uri)
		if err != nil {
			continue
		}
		key := lintPathKey(path)
		if other, ok := byPath[key]; ok && (other == nil || other.Text != f.Text) {
			byPath[key] = nil
		} else {
			byPath[key] = &snapshot
		}
	}
	return byURI, byPath
}

func (h *langHandler) lint(ctx context.Context, uri DocumentURI, eventType eventType) (map[DocumentURI][]Diagnostic, error) {
	// Snapshot the shared state under the lock: this function runs in its
	// own goroutine and must not touch h.files or h.configs while the
	// handler goroutine mutates them.
	h.mu.Lock()
	f, ok := h.files[uri]
	if !ok {
		h.mu.Unlock()
		return nil, fmt.Errorf("document not found: %v", uri)
	}
	file := *f
	loglevel := h.loglevel
	logger := h.logger
	langConfigs := append([]Language{}, h.configs[file.LanguageID]...)
	wildcardConfigs := append([]Language{}, h.configs[wildcard]...)
	h.mu.Unlock()

	fname, err := fromURI(uri)
	if err != nil {
		return nil, fmt.Errorf("invalid uri: %v: %v", err, uri)
	}
	fname = filepath.ToSlash(fname)

	var configs []Language
	for _, cfg := range langConfigs {
		// if we require markers and find that they dont exist we do not add the configuration
		if dir := matchRootPath(fname, cfg.RootMarkers); dir == "" && cfg.RequireMarker == true {
			continue
		}
		switch eventType {
		case eventTypeOpen:
			// if LintAfterOpen is not true, ignore didOpen
			if !cfg.LintAfterOpen {
				continue
			}
		case eventTypeChange:
			// if LintOnSave is true, ignore didChange
			if cfg.LintOnSave {
				continue
			}
		default:
		}
		if cfg.LintCommand != "" {
			configs = append(configs, cfg)
		}
	}
	for _, cfg := range wildcardConfigs {
		if cfg.LintCommand != "" {
			configs = append(configs, cfg)
		}
	}

	if len(configs) == 0 {
		if loglevel >= 1 {
			logger.Printf("lint for LanguageID not supported: %v", file.LanguageID)
		}
		return map[DocumentURI][]Diagnostic{}, nil
	}

	uriToDiagnostics := map[DocumentURI][]Diagnostic{
		uri: {},
	}
	var byURI map[DocumentURI]*File
	var byPath map[string]*File
	publishedURIs := make(map[DocumentURI]struct{})
	for i, config := range configs {
		// To publish empty diagnostics when errors are fixed
		if config.LintWorkspace {
			h.mu.Lock()
			if byURI == nil {
				byURI, byPath = snapshotLintFiles(h.files)
			}
			for lastPublishedURI := range h.lastPublishedURIs[file.LanguageID] {
				if _, ok := uriToDiagnostics[lastPublishedURI]; !ok {
					uriToDiagnostics[lastPublishedURI] = []Diagnostic{}
				}
			}
			h.mu.Unlock()
		}

		if config.LintCommand == "" {
			continue
		}

		command := config.LintCommand
		if !config.LintStdin && !config.LintWorkspace && !strings.Contains(command, "${INPUT}") {
			command = command + " ${INPUT}"
		}
		rootPath := h.findRootPath(fname, config)
		command = replaceCommandInputFilename(command, fname, rootPath)

		formats := config.LintFormats
		if len(formats) == 0 {
			formats = []string{"%f:%l:%c:%m", "%f:%l:%m"}
		}

		efms, err := errorformat.NewErrorformat(formats)
		if err != nil {
			return nil, fmt.Errorf("invalid error-format: %v", config.LintFormats)
		}

		var cmd *exec.Cmd
		if isWindows {
			cmd = exec.CommandContext(ctx, "cmd", "/c", command)
		} else {
			cmd = killableCommand(ctx, command)
		}
		cmd.Dir = rootPath
		cmd.Env = append(os.Environ(), config.Env...)
		if config.LintStdin {
			cmd.Stdin = strings.NewReader(file.Text)
		}
		b, err := cmd.CombinedOutput()
		if err != nil {
			if succeeded(err) {
				return nil, nil
			}
		}
		// Most of lint tools exit with non-zero value. But some commands
		// return with zero value. We can not handle the output is real result
		// or output of usage. So efm-langserver ignore that command exiting
		// with zero-value. So if you want to handle the command which exit
		// with zero value, please specify lint-ignore-exit-code.
		if err == nil && !config.LintIgnoreExitCode {
			h.logMessage(LogError, "command `"+command+"` exit with zero. probably you forgot to specify `lint-ignore-exit-code: true`.")
			continue
		}
		if loglevel >= 3 {
			logger.Println(command+":", string(b))
		}
		var source *string
		if config.LintSource != "" {
			source = &configs[i].LintSource
		}

		var prefix string
		if config.Prefix != "" {
			prefix = fmt.Sprintf("[%s] ", config.Prefix)
		}

		scanner := efms.NewScanner(bytes.NewReader(b))
		for scanner.Scan() {
			entry := scanner.Entry()
			if !entry.Valid {
				continue
			}
			if config.LintStdin && isFilename(entry.Filename) {
				entry.Filename = fname
				path, err := filepath.Abs(entry.Filename)
				if err != nil {
					continue
				}
				path = filepath.ToSlash(path)
				if isWindows && strings.ToLower(path) != strings.ToLower(fname) {
					continue
				} else if path != fname {
					continue
				}
			} else {
				entry.Filename = filepath.ToSlash(entry.Filename)
			}
			// entry.Col is expected to be one based, if the linter returns zero based we
			// have the ability to add an offset here.
			// We only add the offset if the linter reports entry.Col > 0 because 0 means the whole line
			if config.LintOffsetColumns > 0 {
				if entry.Col > 0 {
					entry.Col = entry.Col + config.LintOffsetColumns
				}
				if entry.EndCol > 0 {
					entry.EndCol = entry.EndCol + config.LintOffsetColumns
				}
			}

			if entry.Lnum == 0 {
				entry.Lnum = 1 // entry.Lnum == 0 indicates the top line, set to 1 because it is subtracted later
			}

			// we allow the config to provide a mapping between LSP types E,W,I,N and whatever categories the linter has
			if len(config.LintCategoryMap) > 0 {
				if mapped, ok := config.LintCategoryMap[string(entry.Type)]; ok && mapped != "" {
					entry.Type = []rune(mapped)[0]
				}
			}

			severity := 1
			if config.LintSeverity != 0 {
				severity = config.LintSeverity
			}

			switch entry.Type {
			case 'E', 'e':
				severity = 1
			case 'W', 'w':
				severity = 2
			case 'I', 'i':
				severity = 3
			case 'N', 'n':
				severity = 4
			}

			diagURI := uri
			if entry.Filename != "" {
				if filepath.IsAbs(entry.Filename) {
					diagURI = toURI(entry.Filename)
				} else {
					diagURI = toURI(filepath.Join(rootPath, entry.Filename))
				}
			}
			diagFname, _ := fromURI(diagURI)
			sameFile := diagFname == fname
			if isWindows {
				sameFile = strings.EqualFold(diagFname, fname)
			}
			if sameFile {
				// Reuse the client's URI so its escaping (e.g. %5B for
				// "[") matches what the client expects.
				diagURI = uri
			} else if !config.LintWorkspace {
				continue
			}

			if config.LintWorkspace {
				publishedURIs[diagURI] = struct{}{}
			}
			start := Position{Line: entry.Lnum - 1 - config.LintOffset}
			word := ""
			if entry.Col > 0 { // A zero column denotes the whole line.
				start.Character = entry.Col - 1
				target := &file
				if !sameFile {
					target = byURI[diagURI]
					if target == nil {
						target = byPath[lintPathKey(diagFname)]
					}
				}
				if target != nil {
					word = target.WordAt(start)
				}
			}
			end := Position{Line: start.Line, Character: start.Character + len([]rune(word))}
			// %e (end line) and %k (end column, exclusive like eslint's
			// endColumn) take precedence over the word-based guess.
			if entry.EndLnum > 0 {
				end.Line = entry.EndLnum - 1 - config.LintOffset
			}
			if entry.EndCol > 0 {
				end.Character = entry.EndCol - 1
			}
			if end.Line < start.Line || (end.Line == start.Line && end.Character < start.Character) {
				end = start
			}
			uriToDiagnostics[diagURI] = append(uriToDiagnostics[diagURI], Diagnostic{
				Range: Range{
					Start: start,
					End:   end,
				},
				Code:     itoaPtrIfNotZero(entry.Nr),
				Message:  prefix + entry.Text,
				Severity: severity,
				Source:   source,
			})
		}
	}

	// Update state here as no possibility of cancelation
	for _, config := range configs {
		if config.LintWorkspace {
			h.mu.Lock()
			h.lastPublishedURIs[file.LanguageID] = publishedURIs
			h.mu.Unlock()
			break
		}
	}
	return uriToDiagnostics, nil
}

func itoaPtrIfNotZero(n int) *string {
	if n == 0 {
		return nil
	}
	s := strconv.Itoa(n)
	return &s
}

func (h *langHandler) closeFile(uri DocumentURI) error {
	h.mu.Lock()
	delete(h.files, uri)
	h.mu.Unlock()
	return nil
}

func (h *langHandler) saveFile(uri DocumentURI) error {
	h.lintRequest(uri, eventTypeSave)
	return nil
}

func (h *langHandler) openFile(uri DocumentURI, languageID string, version int) error {
	f := &File{
		Text:       "",
		LanguageID: languageID,
		Version:    version,
	}
	h.mu.Lock()
	h.files[uri] = f
	h.mu.Unlock()
	return nil
}

func (h *langHandler) updateFile(uri DocumentURI, text string, version *int, eventType eventType) error {
	h.mu.Lock()
	f, ok := h.files[uri]
	if !ok {
		h.mu.Unlock()
		return fmt.Errorf("document not found: %v", uri)
	}
	f.Text = text
	if version != nil {
		f.Version = *version
	}
	h.mu.Unlock()

	h.lintRequest(uri, eventType)
	return nil
}

func (h *langHandler) configFor(uri DocumentURI) []Language {
	f, ok := h.files[uri]
	if !ok {
		return []Language{}
	}
	c, ok := h.configs[f.LanguageID]
	if !ok {
		return []Language{}
	}
	return c
}

func (h *langHandler) addFolder(folder string) {
	folder = filepath.Clean(folder)
	h.mu.Lock()
	defer h.mu.Unlock()
	found := false
	for _, cur := range h.folders {
		if cur == folder {
			found = true
			break
		}
	}
	if !found {
		h.folders = append(h.folders, folder)
	}
}

func (h *langHandler) handle(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) (result any, err error) {
	switch req.Method {
	case "initialize":
		return h.handleInitialize(ctx, conn, req)
	case "initialized":
		return
	case "shutdown":
		return h.handleShutdown(ctx, conn, req)
	case "textDocument/didOpen":
		return h.handleTextDocumentDidOpen(ctx, conn, req)
	case "textDocument/didChange":
		return h.handleTextDocumentDidChange(ctx, conn, req)
	case "textDocument/didSave":
		return h.handleTextDocumentDidSave(ctx, conn, req)
	case "textDocument/didClose":
		return h.handleTextDocumentDidClose(ctx, conn, req)
	case "textDocument/formatting":
		return h.handleTextDocumentFormatting(ctx, conn, req)
	case "textDocument/rangeFormatting":
		return h.handleTextDocumentRangeFormatting(ctx, conn, req)
	case "textDocument/documentSymbol":
		return h.handleTextDocumentSymbol(ctx, conn, req)
	case "textDocument/completion":
		return h.handleTextDocumentCompletion(ctx, conn, req)
	case "textDocument/definition":
		return h.handleTextDocumentDefinition(ctx, conn, req)
	case "textDocument/hover":
		return h.handleTextDocumentHover(ctx, conn, req)
	case "textDocument/codeAction":
		return h.handleTextDocumentCodeAction(ctx, conn, req)
	case "workspace/executeCommand":
		return h.handleWorkspaceExecuteCommand(ctx, conn, req)
	case "workspace/didChangeConfiguration":
		return h.handleWorkspaceDidChangeConfiguration(ctx, conn, req)
	case "workspace/didChangeWorkspaceFolders":
		return h.handleDidChangeWorkspaceWorkspaceFolders(ctx, conn, req)
	case "workspace/workspaceFolders":
		return h.handleWorkspaceWorkspaceFolders(ctx, conn, req)
	}

	// LSP requires servers to ignore notifications they do not handle
	// (e.g. window/progress, $/setTrace) instead of responding with an
	// error.
	if req.Notif {
		if h.loglevel >= 1 {
			h.logger.Printf("notification not supported: %s", req.Method)
		}
		return nil, nil
	}

	return nil, &jsonrpc2.Error{Code: jsonrpc2.CodeMethodNotFound, Message: fmt.Sprintf("method not supported: %s", req.Method)}
}

func replaceCommandInputFilename(command, fname, rootPath string) string {
	ext := filepath.Ext(fname)
	ext = strings.TrimPrefix(ext, ".")

	command = strings.Replace(command, "${INPUT}", escapeBrackets(fname), -1)
	command = strings.Replace(command, "${FILEEXT}", ext, -1)
	command = strings.Replace(command, "${FILENAME}", escapeBrackets(filepath.FromSlash(fname)), -1)
	command = strings.Replace(command, "${ROOT}", escapeBrackets(rootPath), -1)

	return command
}

func escapeBrackets(path string) string {
	path = strings.Replace(path, "(", `\(`, -1)
	path = strings.Replace(path, ")", `\)`, -1)

	return path
}

func succeeded(err error) bool {
	exitErr, ok := err.(*exec.ExitError)
	// When the context is canceled, the process is killed,
	// and the exit code is -1
	return ok && exitErr.ExitCode() < 0
}
