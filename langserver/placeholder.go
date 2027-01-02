package langserver

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// placeholder is a ${name} that a configured command can contain.
type placeholder struct {
	name  string
	value string
}

// placeholderEnvPrefix keeps the variables that carry placeholder values
// apart from variables of the same name that the user or a tool relies on.
const placeholderEnvPrefix = "EFM_"

// inputArgument is appended to a command that takes a filename but does not
// say where.
var inputArgument = func() string {
	if runtime.GOOS == "windows" {
		return " ${INPUT}"
	}
	return ` "${INPUT}"`
}()

var placeholderPattern = regexp.MustCompile(`\${[^}]*}`)

// braced returns the text ${name}.
func braced(name string) string {
	return "${" + name + "}"
}

func filePlaceholders(fname, rootPath string) []placeholder {
	path := func(s string) string { return s }
	if runtime.GOOS == "windows" {
		path = escapeBrackets
	}
	return []placeholder{
		{"INPUT", path(fname)},
		{"FILEEXT", strings.TrimPrefix(filepath.Ext(fname), ".")},
		{"FILENAME", path(filepath.FromSlash(fname))},
		{"ROOT", path(rootPath)},
	}
}

// expandPlaceholders prepares command to be run by the shell. It returns the
// command and the environment variables it needs.
//
// With sh, each placeholder becomes a reference to an environment variable,
// so that the shell never parses the value: a filename may contain spaces,
// brackets, quotes or semicolons. cmd.exe expands variables before it parses
// the command, which would gain nothing, so there the values are substituted.
func expandPlaceholders(command string, placeholders []placeholder) (string, []string) {
	if runtime.GOOS == "windows" {
		return substitutePlaceholders(command, placeholders), nil
	}
	env := make([]string, len(placeholders))
	for i, p := range placeholders {
		env[i] = placeholderEnvPrefix + p.name + "=" + p.value
	}
	return referPlaceholders(command, placeholders), env
}

// referPlaceholders replaces each placeholder in an sh command with a
// reference to its environment variable. Nothing is expanded in single
// quotes, so there the reference is put in double quotes between them.
func referPlaceholders(command string, placeholders []placeholder) string {
	var out strings.Builder
	var quote byte // the quote that i is in, or 0
	for i := 0; i < len(command); {
		if name := placeholderAt(command[i:], placeholders); name != "" {
			ref := braced(placeholderEnvPrefix + name)
			if quote == '\'' {
				ref = `'"` + ref + `"'`
			}
			out.WriteString(ref)
			i += len(braced(name))
			continue
		}
		n := 1
		switch c := command[i]; {
		case quote == '\'':
			if c == '\'' {
				quote = 0
			}
		case c == '\\' && i+1 < len(command):
			n = 2
		case c == '"':
			if quote == '"' {
				quote = 0
			} else {
				quote = '"'
			}
		case quote == 0 && c == '\'':
			quote = '\''
		case quote == 0 && c == '#' && (i == 0 || strings.IndexByte(" \t\n;", command[i-1]) >= 0):
			// A quote in a comment does not open a string.
			if n = strings.IndexByte(command[i:], '\n'); n < 0 {
				n = len(command) - i
			}
		}
		out.WriteString(command[i : i+n])
		i += n
	}
	return out.String()
}

// placeholderAt returns the name of the placeholder that s starts with, or "".
func placeholderAt(s string, placeholders []placeholder) string {
	for _, p := range placeholders {
		if strings.HasPrefix(s, braced(p.name)) {
			return p.name
		}
	}
	return ""
}

// substitutePlaceholders replaces each placeholder in s with its value.
func substitutePlaceholders(s string, placeholders []placeholder) string {
	for _, p := range placeholders {
		s = strings.ReplaceAll(s, braced(p.name), p.value)
	}
	return s
}

// removeUnfilledPlaceholders removes the placeholders for which there was no
// value, and keeps the references made by expandPlaceholders.
func removeUnfilledPlaceholders(command string) string {
	return placeholderPattern.ReplaceAllStringFunc(command, func(s string) string {
		if runtime.GOOS != "windows" && strings.HasPrefix(s, "${"+placeholderEnvPrefix) {
			return s
		}
		return ""
	})
}

// commandEnv is the environment of a command.
func commandEnv(configEnv, placeholderEnv []string) []string {
	env := append(os.Environ(), configEnv...)
	return append(env, placeholderEnv...)
}

func escapeBrackets(path string) string {
	path = strings.Replace(path, "(", `\(`, -1)
	path = strings.Replace(path, ")", `\)`, -1)

	return path
}
