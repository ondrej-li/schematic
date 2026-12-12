package snapshot

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const ManifestFilename = "manifest.json"

// Manifest tracks the ordered history of release snapshots stored in a directory.
type Manifest struct {
	CurrentRelease string         `json:"current_release"`
	Releases       []ReleaseEntry `json:"releases"`
}

// ReleaseEntry records a single immutable release snapshot and its generated diff script.
type ReleaseEntry struct {
	Version      string    `json:"version"`
	SnapshotFile string    `json:"snapshot_file"`
	DiffFile     string    `json:"diff_file,omitempty"`
	Digest       string    `json:"digest"`
	Parent       string    `json:"parent,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
}

// Load reads and validates a snapshot JSON file from disk.
func Load(path string) (*Snapshot, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read snapshot %s: %w", path, err)
	}
	s, err := ParseBytes(b)
	if err != nil {
		return nil, fmt.Errorf("parse snapshot %s: %w", path, err)
	}
	return s, nil
}

// ParseBytes unmarshals and normalizes a snapshot JSON payload.
func ParseBytes(data []byte) (*Snapshot, error) {
	var s Snapshot
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("unmarshal snapshot json: %w", err)
	}
	s.Normalize()
	return &s, nil
}

// Save normalizes and writes a snapshot atomically as pretty-printed JSON to disk.
func Save(path string, s *Snapshot) error {
	s.Normalize()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create snapshot dir: %w", err)
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal snapshot: %w", err)
	}
	b = append(b, '\n')
	if err := writeFileAtomic(path, b, 0o644); err != nil {
		return fmt.Errorf("write snapshot %s: %w", path, err)
	}
	return nil
}

// LoadManifest reads manifest.json from dir, returning an empty Manifest if it does not exist yet.
func LoadManifest(dir string) (*Manifest, error) {
	path := filepath.Join(dir, ManifestFilename)
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &Manifest{}, nil
		}
		return nil, fmt.Errorf("read manifest %s: %w", path, err)
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("parse manifest %s: %w", path, err)
	}
	return &m, nil
}

// SaveManifest writes manifest.json atomically into dir.
func SaveManifest(dir string, m *Manifest) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create manifest dir: %w", err)
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal manifest: %w", err)
	}
	b = append(b, '\n')
	path := filepath.Join(dir, ManifestFilename)
	if err := writeFileAtomic(path, b, 0o644); err != nil {
		return fmt.Errorf("write manifest %s: %w", path, err)
	}
	return nil
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".schematic-tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// HasRelease reports whether version already exists in the manifest.
func (m *Manifest) HasRelease(version string) bool {
	for _, r := range m.Releases {
		if r.Version == version {
			return true
		}
	}
	return false
}

// FindRelease returns the ReleaseEntry for version, or nil.
func (m *Manifest) FindRelease(version string) *ReleaseEntry {
	for i := range m.Releases {
		if m.Releases[i].Version == version {
			return &m.Releases[i]
		}
	}
	return nil
}

// LatestSnapshot loads the snapshot for CurrentRelease, or returns Empty() if no releases exist.
func LatestSnapshot(dir string) (*Snapshot, *Manifest, error) {
	m, err := LoadManifest(dir)
	if err != nil {
		return nil, nil, err
	}
	if m.CurrentRelease == "" {
		return Empty(), m, nil
	}
	entry := m.FindRelease(m.CurrentRelease)
	if entry == nil {
		return nil, nil, fmt.Errorf("manifest current_release %q not found in releases list", m.CurrentRelease)
	}
	snap, err := Load(filepath.Join(dir, entry.SnapshotFile))
	if err != nil {
		return nil, nil, err
	}
	return snap, m, nil
}
