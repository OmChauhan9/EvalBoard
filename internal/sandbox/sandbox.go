// Package sandbox creates isolated temporary working directories for benchmark
// jobs and captures file diffs before cleanup.
package sandbox

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	maxSnapshotBytes = 1 << 20 // 1 MiB per file
	maxDiffBytes     = 64 << 10
)

type fileSnap struct {
	data      []byte
	truncated bool
}

// Dir is a temporary workspace populated from an optional fixture directory.
type Dir struct {
	path    string
	initial map[string]fileSnap
}

// Create allocates a fresh temp directory and copies regular files from srcDir
// into it when srcDir is non-empty. Symlinks inside srcDir are rejected so
// fixtures cannot escape their directory.
func Create(srcDir string) (*Dir, error) {
	tmp, err := os.MkdirTemp("", "evalboard-*")
	if err != nil {
		return nil, fmt.Errorf("create sandbox: %w", err)
	}
	if srcDir != "" {
		if err := copyTree(srcDir, tmp); err != nil {
			_ = os.RemoveAll(tmp)
			return nil, fmt.Errorf("populate sandbox from %s: %w", srcDir, err)
		}
	}
	initial, err := snapshot(tmp)
	if err != nil {
		_ = os.RemoveAll(tmp)
		return nil, fmt.Errorf("snapshot sandbox: %w", err)
	}
	return &Dir{path: tmp, initial: initial}, nil
}

// Path returns the absolute path to the sandbox directory.
func (d *Dir) Path() string { return d.path }

// Cleanup removes the sandbox directory and all of its contents.
func (d *Dir) Cleanup() error {
	if d == nil || d.path == "" {
		return nil
	}
	return os.RemoveAll(d.path)
}

// Diff compares the current files in the sandbox against its initial snapshot
// and returns a human-readable diff of added, modified, and deleted files.
func (d *Dir) Diff() (string, error) {
	if d == nil || d.path == "" {
		return "", nil
	}
	current, err := snapshot(d.path)
	if err != nil {
		return "", err
	}

	seen := map[string]bool{}
	var paths []string
	for p := range d.initial {
		seen[p] = true
		paths = append(paths, p)
	}
	for p := range current {
		if !seen[p] {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)

	var b strings.Builder
	for _, p := range paths {
		oldSnap, hadOld := d.initial[p]
		newSnap, hasNew := current[p]

		switch {
		case !hadOld && hasNew:
			fmt.Fprintf(&b, "--- /dev/null\n+++ b/%s\n", p)
			writeSingleSide(&b, '+', newSnap)
		case hadOld && !hasNew:
			fmt.Fprintf(&b, "--- a/%s\n+++ /dev/null\n", p)
			writeSingleSide(&b, '-', oldSnap)
		case !bytes.Equal(oldSnap.data, newSnap.data) || oldSnap.truncated != newSnap.truncated:
			fmt.Fprintf(&b, "--- a/%s\n+++ b/%s\n", p, p)
			writeModified(&b, oldSnap, newSnap)
		}
		if b.Len() > maxDiffBytes {
			return b.String()[:maxDiffBytes] + "\n... (diff truncated)\n", nil
		}
	}
	return b.String(), nil
}

func copyTree(srcDir, dstDir string) error {
	info, err := os.Lstat(srcDir)
	if err != nil {
		return err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("symlinks are not allowed in sandbox fixtures: %s", srcDir)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", srcDir)
	}
	return filepath.WalkDir(srcDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == srcDir {
			return nil
		}
		if entry.IsDir() && entry.Name() == ".git" {
			return filepath.SkipDir
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("symlinks are not allowed in sandbox fixtures: %s", path)
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		dst := filepath.Join(dstDir, rel)
		if entry.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		return copyFile(path, dst)
	})
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	info, err := in.Stat()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func snapshot(root string) (map[string]fileSnap, error) {
	files := map[string]fileSnap{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == root {
			return nil
		}
		if entry.IsDir() {
			if entry.Name() == ".git" || entry.Name() == "__pycache__" {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		if strings.HasSuffix(entry.Name(), ".pyc") || strings.HasSuffix(entry.Name(), ".class") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		snap, err := readSnap(path)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = snap
		return nil
	})
	return files, err
}

func readSnap(path string) (fileSnap, error) {
	f, err := os.Open(path)
	if err != nil {
		return fileSnap{}, err
	}
	defer f.Close()

	buf, err := io.ReadAll(io.LimitReader(f, maxSnapshotBytes+1))
	if err != nil {
		return fileSnap{}, err
	}
	if len(buf) > maxSnapshotBytes {
		return fileSnap{data: buf[:maxSnapshotBytes], truncated: true}, nil
	}
	return fileSnap{data: buf}, nil
}

func isText(b []byte) bool {
	return utf8.Valid(b) && !bytes.ContainsRune(b, 0)
}

func writeSingleSide(b *strings.Builder, prefix byte, s fileSnap) {
	if !isText(s.data) {
		fmt.Fprintf(b, "%c(binary file, %d bytes)\n", prefix, len(s.data))
		return
	}
	for _, line := range splitLines(string(s.data)) {
		fmt.Fprintf(b, "%c%s\n", prefix, line)
	}
	if s.truncated {
		fmt.Fprintf(b, "%c... (file truncated)\n", prefix)
	}
}

func writeModified(b *strings.Builder, oldSnap, newSnap fileSnap) {
	if !isText(oldSnap.data) || !isText(newSnap.data) {
		fmt.Fprintf(b, "Binary files differ (%d bytes -> %d bytes)\n", len(oldSnap.data), len(newSnap.data))
		return
	}
	oldLines := splitLines(string(oldSnap.data))
	newLines := splitLines(string(newSnap.data))

	// Trim matching prefix and suffix so small edits produce concise hunks.
	prefix := 0
	for prefix < len(oldLines) && prefix < len(newLines) && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	oldEnd, newEnd := len(oldLines), len(newLines)
	for oldEnd > prefix && newEnd > prefix && oldLines[oldEnd-1] == newLines[newEnd-1] {
		oldEnd--
		newEnd--
	}
	fmt.Fprintf(b, "@@ -%d,%d +%d,%d @@\n", prefix+1, oldEnd-prefix, prefix+1, newEnd-prefix)
	for _, line := range oldLines[prefix:oldEnd] {
		fmt.Fprintf(b, "-%s\n", line)
	}
	for _, line := range newLines[prefix:newEnd] {
		fmt.Fprintf(b, "+%s\n", line)
	}
}

func splitLines(s string) []string {
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}
