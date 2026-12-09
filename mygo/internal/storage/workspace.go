package storage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"

	"oss-studio/internal/models"
)

// WorkspaceStore reads and writes workspace.json in the platform config directory.
// Windows: %LOCALAPPDATA%\OSS-Studio\workspace.json
// macOS:   ~/Library/Application Support/OSS-Studio/workspace.json
type WorkspaceStore struct {
	path string
}

// NewWorkspaceStore creates a store backed by the standard OSS Studio workspace path.
func NewWorkspaceStore() *WorkspaceStore {
	baseDir := ""
	if runtime.GOOS == "windows" {
		baseDir = os.Getenv("LOCALAPPDATA")
	} else if dir, err := os.UserConfigDir(); err == nil {
		baseDir = dir
	}
	if baseDir == "" {
		baseDir = "."
	}
	return &WorkspaceStore{
		path: filepath.Join(baseDir, "OSS-Studio", "workspace.json"),
	}
}

// Load reads and normalizes workspace.json, falling back to defaults if absent or invalid.
func (s *WorkspaceStore) Load() models.WorkspaceState {
	state := models.DefaultWorkspaceState()
	data, err := os.ReadFile(s.path)
	if err == nil {
		// Unmarshal onto default state so omitted fields keep Rust-compatible defaults.
		parsed := models.DefaultWorkspaceState()
		if err := json.Unmarshal(data, &parsed); err == nil {
			state = parsed
		}
	}
	state.Normalize()
	return state
}

// Save writes workspace.json with pretty indentation.
func (s *WorkspaceStore) Save(state models.WorkspaceState) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.path, data, 0o600)
}
