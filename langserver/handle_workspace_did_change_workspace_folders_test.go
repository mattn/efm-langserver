package langserver

import (
	"slices"
	"testing"
)

func TestDidChangeWorkspaceFolders(t *testing.T) {
	a := WorkspaceFolder{URI: "file:///a"}
	b := WorkspaceFolder{URI: "file:///b"}
	c := WorkspaceFolder{URI: "file:///c"}
	d := WorkspaceFolder{URI: "file:///d"}

	for _, tt := range []struct {
		name           string
		added, removed []WorkspaceFolder
		want           []string
	}{
		{"add only", []WorkspaceFolder{d}, nil, []string{"/a", "/b", "/c", "/d"}},
		{"remove two", nil, []WorkspaceFolder{a, c}, []string{"/b"}},
		{"replace two", []WorkspaceFolder{d}, []WorkspaceFolder{a, b}, []string{"/c", "/d"}},
		{"duplicates", []WorkspaceFolder{b, d, d}, nil, []string{"/a", "/b", "/c", "/d"}},
		{"no changes", nil, nil, []string{"/a", "/b", "/c"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := &langHandler{folders: []string{"/a", "/b", "/c"}}
			_, err := h.didChangeWorkspaceFolders(&DidChangeWorkspaceFoldersParams{
				Event: WorkspaceFoldersChangeEvent{Added: tt.added, Removed: tt.removed},
			})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(h.folders, tt.want) {
				t.Fatalf("folders = %v, want %v", h.folders, tt.want)
			}
		})
	}
}
