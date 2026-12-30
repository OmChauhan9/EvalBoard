package importer

import (
	"cmp"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const maxBatchPreviewPeeks = 200

// ProjectInfo summarizes one local session folder (such as a Claude Code
// project directory or an Antigravity transcript root) for batch import.
type ProjectInfo struct {
	Dir           string    `json:"dir"`
	Name          string    `json:"name"`
	Folder        string    `json:"folder"`
	Source        string    `json:"source"`
	SessionCount  int       `json:"session_count"`
	NestedCount   int       `json:"nested_count,omitempty"`
	ImportedCount int       `json:"imported_count"`
	OldestAt      time.Time `json:"oldest_at"`
	NewestAt      time.Time `json:"newest_at"`
}

// ProjectSession extends SessionInfo with project grouping and duplicate status.
type ProjectSession struct {
	SessionInfo
	ProjectDir      string `json:"project_dir"`
	AlreadyImported bool   `json:"already_imported,omitempty"`
}

// CanonicalPath normalizes a filesystem path by resolving symlinks (falling
// back to Abs/Clean) so duplicate detection stays consistent across aliases
// such as /var vs /private/var on macOS.
func CanonicalPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(path)
}

// ValidateProjectDir checks that dir is an accessible directory contained
// inside (or equal to) one of roots and returns the matching DiscoveryRoot.
func ValidateProjectDir(dir string, roots []DiscoveryRoot) (DiscoveryRoot, error) {
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return DiscoveryRoot{}, fmt.Errorf("project directory not accessible: %w", err)
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return DiscoveryRoot{}, fmt.Errorf("project path is not a directory")
	}
	resolved = filepath.Clean(resolved)
	for _, root := range roots {
		rootResolved, err := filepath.EvalSymlinks(root.Dir)
		if err != nil {
			continue
		}
		rootResolved = filepath.Clean(rootResolved)
		if resolved == rootResolved {
			return root, nil
		}
		rel, err := filepath.Rel(rootResolved, resolved)
		if err == nil && filepath.IsLocal(rel) {
			return root, nil
		}
	}
	return DiscoveryRoot{}, fmt.Errorf("project directory is outside configured session transcript roots")
}

// DiscoverProjects lists all local project folders (Claude Code project dirs
// and Antigravity transcript roots) with full session counts, date ranges, and
// already-imported counts—without any 100-session recency cutoff.
func DiscoverProjects(roots []DiscoveryRoot, includeNested bool, imported map[string]bool) ([]ProjectInfo, error) {
	var projects []ProjectInfo
	for _, root := range roots {
		if root.Dir == "" {
			continue
		}
		if _, err := os.Stat(root.Dir); err != nil {
			continue
		}
		if root.FileName == "" {
			entries, err := os.ReadDir(root.Dir)
			if err != nil {
				continue
			}
			for _, entry := range entries {
				if !entry.IsDir() || entry.Name() == ".git" || entry.Name() == "node_modules" {
					continue
				}
				projDir := filepath.Join(root.Dir, entry.Name())
				topFiles, nestedFiles := collectTranscriptFiles(projDir, root.Source, "", true)
				active := topFiles
				if includeNested {
					active = append(slices.Clone(topFiles), nestedFiles...)
				}
				if len(active) == 0 {
					continue
				}
				proj := summarizeProject(projDir, entry.Name(), root.Source, active, len(nestedFiles), imported)
				projects = append(projects, proj)
			}
		} else {
			files, _ := collectTranscriptFiles(root.Dir, root.Source, root.FileName, true)
			if len(files) == 0 {
				continue
			}
			name := antigravityRootName(root.Dir)
			proj := summarizeProject(root.Dir, filepath.Base(root.Dir), root.Source, files, 0, imported)
			proj.Name = name
			projects = append(projects, proj)
		}
	}

	slices.SortFunc(projects, func(a, b ProjectInfo) int {
		if c := b.NewestAt.Compare(a.NewestAt); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return projects, nil
}

// ListProjectSessions collects all transcript files in dirs (each validated
// against roots), sorted newest first, with lightweight previews and duplicate
// flags. Unlike Discover, there is no 100-session cutoff.
func ListProjectSessions(dirs []string, roots []DiscoveryRoot, includeNested bool, imported map[string]bool) ([]ProjectSession, error) {
	type entry struct {
		file       candidateFile
		projectDir string
		project    string
	}
	seen := map[string]bool{}
	var all []entry

	for _, rawDir := range dirs {
		root, err := ValidateProjectDir(rawDir, roots)
		if err != nil {
			return nil, err
		}
		canonDir := CanonicalPath(rawDir)
		var files []candidateFile
		if root.FileName == "" {
			topFiles, nestedFiles := collectTranscriptFiles(canonDir, root.Source, "", includeNested)
			files = topFiles
			if includeNested {
				files = append(files, nestedFiles...)
			}
		} else {
			files, _ = collectTranscriptFiles(canonDir, root.Source, root.FileName, true)
		}
		fallbackName := projectFallbackName(canonDir, root)
		for _, f := range files {
			cp := CanonicalPath(f.path)
			if seen[cp] {
				continue
			}
			seen[cp] = true
			all = append(all, entry{
				file:       candidateFile{path: cp, source: f.source, mod: f.mod, size: f.size},
				projectDir: canonDir,
				project:    fallbackName,
			})
		}
	}

	slices.SortFunc(all, func(a, b entry) int {
		if c := b.file.mod.Compare(a.file.mod); c != 0 {
			return c
		}
		return cmp.Compare(a.file.path, b.file.path)
	})

	sessions := make([]ProjectSession, 0, len(all))
	for i, item := range all {
		info := SessionInfo{
			Path:       item.file.path,
			Source:     item.file.source,
			ModifiedAt: item.file.mod,
			SizeBytes:  item.file.size,
		}
		if i < maxBatchPreviewPeeks {
			peekSession(&info)
			// Avoid peekSession's raw parent-dir fallback (e.g. "-Users-..." or
			// "subagents") diverging from the >200 fallback name when CWD is absent.
			if info.Project == filepath.Base(filepath.Dir(info.Path)) {
				info.Project = ""
			}
		} else {
			info.SessionID = inferSessionID(info.Path)
		}
		if info.Project == "" {
			info.Project = item.project
		}
		sessions = append(sessions, ProjectSession{
			SessionInfo:     info,
			ProjectDir:      item.projectDir,
			AlreadyImported: imported[item.file.path],
		})
	}
	return sessions, nil
}

// CollectFilesInDir returns all regular .jsonl transcript files inside a local
// directory for CLI folder imports (no discovery-root restriction since the
// user passed the path directly on the command line).
func CollectFilesInDir(dir string, recursive bool) ([]string, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", dir)
	}
	resolved := CanonicalPath(dir)
	topFiles, nestedFiles := collectTranscriptFiles(resolved, "", "", recursive)
	files := topFiles
	if recursive {
		files = append(files, nestedFiles...)
	}
	slices.SortFunc(files, func(a, b candidateFile) int {
		if c := b.mod.Compare(a.mod); c != 0 {
			return c
		}
		return cmp.Compare(a.path, b.path)
	})
	out := make([]string, 0, len(files))
	for _, f := range files {
		out = append(out, CanonicalPath(f.path))
	}
	return out, nil
}

func collectTranscriptFiles(dir, source, exactFileName string, walkNested bool) (top []candidateFile, nested []candidateFile) {
	cleanRoot := filepath.Clean(dir)
	_ = filepath.WalkDir(cleanRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if path != cleanRoot {
				if d.Name() == ".git" || d.Name() == "node_modules" {
					return filepath.SkipDir
				}
				if !walkNested && exactFileName == "" {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		name := d.Name()
		if exactFileName != "" {
			if name != exactFileName {
				return nil
			}
		} else if !strings.HasSuffix(name, ".jsonl") {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() == 0 {
			return nil
		}
		cf := candidateFile{
			path:   path,
			source: source,
			mod:    info.ModTime().UTC(),
			size:   info.Size(),
		}
		if exactFileName == "" && filepath.Dir(path) != cleanRoot {
			nested = append(nested, cf)
		} else {
			top = append(top, cf)
		}
		return nil
	})
	return top, nested
}

func summarizeProject(dir, folder, source string, files []candidateFile, nestedCount int, imported map[string]bool) ProjectInfo {
	slices.SortFunc(files, func(a, b candidateFile) int {
		return b.mod.Compare(a.mod)
	})
	canonDir := CanonicalPath(dir)
	oldest := files[len(files)-1].mod
	newest := files[0].mod

	importedCount := 0
	for _, f := range files {
		if imported[CanonicalPath(f.path)] {
			importedCount++
		}
	}

	// Peek only the newest session to get a clean human project name from CWD.
	name := ""
	if source == "claude" && len(files) > 0 {
		sample := SessionInfo{Path: files[0].path, Source: source}
		peekSession(&sample)
		if sample.Project != "" && sample.Project != folder {
			name = sample.Project
		}
	}
	if name == "" {
		name = cleanFolderName(folder)
	}

	return ProjectInfo{
		Dir:           canonDir,
		Name:          name,
		Folder:        folder,
		Source:        source,
		SessionCount:  len(files),
		NestedCount:   nestedCount,
		ImportedCount: importedCount,
		OldestAt:      oldest,
		NewestAt:      newest,
	}
}

func cleanFolderName(folder string) string {
	// Claude encodes paths like "-Users-alice-EvalBoard". If CWD wasn't present,
	// keep the raw folder if short, or extract the trailing segment cleanly.
	trimmed := strings.TrimPrefix(folder, "-")
	parts := strings.Split(trimmed, "-")
	if len(parts) >= 3 && (parts[0] == "Users" || parts[0] == "home") {
		return strings.Join(parts[2:], "-")
	}
	return folder
}

func antigravityRootName(dir string) string {
	lower := strings.ToLower(dir)
	switch {
	case strings.Contains(lower, ".t3"):
		return "Antigravity (T3)"
	case strings.Contains(lower, ".gemini"):
		return "Antigravity (Brain)"
	default:
		return "Antigravity (" + filepath.Base(dir) + ")"
	}
}

func projectFallbackName(dir string, root DiscoveryRoot) string {
	if root.FileName != "" {
		return antigravityRootName(root.Dir)
	}
	return cleanFolderName(filepath.Base(dir))
}
