package importer

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const peekBytesLimit = 64 << 10

// DiscoveryRoot configures one local directory tree scanned for transcripts.
type DiscoveryRoot struct {
	Source   string // "claude" or "agy"
	Dir      string
	FileName string // exact filename match (e.g. "transcript.jsonl"), or empty for any "*.jsonl"
}

// SessionInfo is lightweight metadata for a discovered local session ready for
// 1-click import.
type SessionInfo struct {
	Path          string    `json:"path"`
	Source        string    `json:"source"`
	SessionID     string    `json:"session_id,omitempty"`
	Project       string    `json:"project,omitempty"`
	Model         string    `json:"model,omitempty"`
	PromptPreview string    `json:"prompt_preview,omitempty"`
	ModifiedAt    time.Time `json:"modified_at"`
	SizeBytes     int64     `json:"size_bytes"`
}

// DefaultRoots returns the standard local Claude Code and Antigravity session
// transcript directories that exist under the user's home folder.
func DefaultRoots() []DiscoveryRoot {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	candidates := []DiscoveryRoot{
		{Source: "claude", Dir: filepath.Join(home, ".claude", "projects")},
		{Source: "agy", Dir: filepath.Join(home, ".t3", "userdata", "providers", "antigravity"), FileName: "transcript.jsonl"},
		{Source: "agy", Dir: filepath.Join(home, ".gemini", "antigravity", "brain"), FileName: "transcript.jsonl"},
	}
	var existing []DiscoveryRoot
	for _, c := range candidates {
		if info, err := os.Stat(c.Dir); err == nil && info.IsDir() {
			existing = append(existing, c)
		}
	}
	return existing
}

type candidateFile struct {
	path   string
	source string
	mod    time.Time
	size   int64
}

// Discover scans roots for local transcript JSONL files, returns up to limit
// most recently modified sessions with lightweight header previews.
func Discover(roots []DiscoveryRoot, limit int) ([]SessionInfo, error) {
	if limit <= 0 {
		limit = 25
	}
	var found []candidateFile
	for _, root := range roots {
		if root.Dir == "" {
			continue
		}
		if _, err := os.Stat(root.Dir); err != nil {
			continue
		}
		_ = filepath.WalkDir(root.Dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if d.Name() == ".git" || d.Name() == "node_modules" {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() {
				return nil
			}
			name := d.Name()
			if root.FileName != "" {
				if name != root.FileName {
					return nil
				}
			} else if !strings.HasSuffix(name, ".jsonl") {
				return nil
			}
			info, err := d.Info()
			if err != nil || info.Size() == 0 {
				return nil
			}
			found = append(found, candidateFile{
				path:   path,
				source: root.Source,
				mod:    info.ModTime().UTC(),
				size:   info.Size(),
			})
			return nil
		})
	}

	slices.SortFunc(found, func(a, b candidateFile) int {
		if c := b.mod.Compare(a.mod); c != 0 {
			return c
		}
		return cmp.Compare(a.path, b.path)
	})
	if len(found) > limit {
		found = found[:limit]
	}

	sessions := make([]SessionInfo, 0, len(found))
	for _, c := range found {
		s := SessionInfo{
			Path:       c.path,
			Source:     c.source,
			ModifiedAt: c.mod,
			SizeBytes:  c.size,
		}
		peekSession(&s)
		sessions = append(sessions, s)
	}
	return sessions, nil
}

// ValidateImportPath checks that path is a regular .jsonl file contained
// inside one of roots (after resolving symlinks), preventing arbitrary local
// file reads through HTTP endpoints.
func ValidateImportPath(path string, roots []DiscoveryRoot) error {
	if !strings.HasSuffix(strings.ToLower(path), ".jsonl") {
		return fmt.Errorf("only .jsonl transcript files can be imported by path")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("transcript file not accessible: %w", err)
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("transcript path is not a regular file")
	}
	for _, root := range roots {
		rootResolved, err := filepath.EvalSymlinks(root.Dir)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(rootResolved, resolved)
		if err == nil && filepath.IsLocal(rel) {
			return nil
		}
	}
	return fmt.Errorf("path is outside configured session transcript directories")
}

func peekSession(s *SessionInfo) {
	f, err := os.Open(s.Path)
	if err != nil {
		return
	}
	defer f.Close()

	data, _ := io.ReadAll(io.LimitReader(f, peekBytesLimit))
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 16<<10), peekBytesLimit)

	for lines := 0; sc.Scan() && lines < 50; lines++ {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var row struct {
			Type      string `json:"type"`
			SessionID string `json:"sessionId"`
			CWD       string `json:"cwd"`
			Model     string `json:"model"`
			Content   string `json:"content"`
			Message   *struct {
				Model   string          `json:"model"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &row) != nil {
			continue
		}
		if s.SessionID == "" && row.SessionID != "" {
			s.SessionID = row.SessionID
		}
		if s.Project == "" && row.CWD != "" {
			s.Project = filepath.Base(row.CWD)
		}
		if s.Model == "" {
			if row.Model != "" {
				s.Model = row.Model
			} else if row.Message != nil && row.Message.Model != "" && row.Message.Model != "<synthetic>" {
				s.Model = row.Message.Model
			}
		}
		if s.PromptPreview == "" {
			switch row.Type {
			case "USER_INPUT":
				if strings.TrimSpace(row.Content) != "" {
					s.PromptPreview = truncateText(row.Content, 120)
				}
			case "user":
				if row.Message != nil {
					if txt := extractPlainMessageText(row.Message.Content); txt != "" {
						s.PromptPreview = truncateText(txt, 120)
					}
				}
			}
		}
		if s.SessionID != "" && s.Model != "" && s.PromptPreview != "" {
			break
		}
	}

	if s.SessionID == "" {
		s.SessionID = inferSessionID(s.Path)
	}
	if s.Project == "" && s.Source == "claude" {
		s.Project = filepath.Base(filepath.Dir(s.Path))
	}
}

func inferSessionID(path string) string {
	base := filepath.Base(path)
	if base == "transcript.jsonl" {
		// brain/<conversation-id>/.system_generated/logs/transcript.jsonl
		if abs, err := filepath.Abs(path); err == nil {
			logs := filepath.Dir(abs)
			if filepath.Base(logs) == "logs" && filepath.Base(filepath.Dir(logs)) == ".system_generated" {
				return filepath.Base(filepath.Dir(filepath.Dir(logs)))
			}
		}
		return ""
	}
	return strings.TrimSuffix(base, ".jsonl")
}
