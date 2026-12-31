package langserver

import (
	"context"
	"encoding/json"
	"path/filepath"

	"github.com/sourcegraph/jsonrpc2"
)

func (h *langHandler) handleDidChangeWorkspaceWorkspaceFolders(_ context.Context, _ *jsonrpc2.Conn, req *jsonrpc2.Request) (result any, err error) {
	if req.Params == nil {
		return nil, &jsonrpc2.Error{Code: jsonrpc2.CodeInvalidParams}
	}

	var params DidChangeWorkspaceFoldersParams
	if err := json.Unmarshal(*req.Params, &params); err != nil {
		return nil, err
	}

	return h.didChangeWorkspaceFolders(&params)
}

func (h *langHandler) didChangeWorkspaceFolders(params *DidChangeWorkspaceFoldersParams) (result any, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()

	removed := make(map[string]bool)
	for _, folder := range params.Event.Removed {
		if path, err := fromURI(folder.URI); err == nil {
			removed[path] = true
		}
	}

	// Keep the existing search order, then append new folders in event order.
	var folders []string
	seen := make(map[string]bool)
	for _, folder := range h.folders {
		path := filepath.ToSlash(folder)
		if !removed[path] {
			folders = append(folders, folder)
			seen[path] = true
		}
	}
	for _, folder := range params.Event.Added {
		if path, err := fromURI(folder.URI); err == nil && !seen[path] {
			folders = append(folders, path)
			seen[path] = true
		}
	}
	h.folders = folders
	return nil, nil
}
