package sandbox_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/OmChauhan9/evalboard/internal/sandbox"
)

func TestCreateCopiesFixturesAndIsolatesMutations(t *testing.T) {
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "pkg", "app.py"), []byte("x = 1\ny = 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	sb, err := sandbox.Create(src)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { _ = sb.Cleanup() })

	// Mutate inside sandbox: modify existing file and add a new file.
	sandboxFile := filepath.Join(sb.Path(), "pkg", "app.py")
	if err := os.WriteFile(sandboxFile, []byte("x = 1\ny = 3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sb.Path(), "notes.txt"), []byte("fixed\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Original source fixture must remain untouched.
	orig, err := os.ReadFile(filepath.Join(src, "pkg", "app.py"))
	if err != nil {
		t.Fatal(err)
	}
	if string(orig) != "x = 1\ny = 2\n" {
		t.Fatalf("source fixture was mutated: %q", orig)
	}

	diff, err := sb.Diff()
	if err != nil {
		t.Fatalf("Diff: %v", err)
	}
	for _, want := range []string{"--- a/pkg/app.py", "+++ b/pkg/app.py", "-y = 2", "+y = 3", "+++ b/notes.txt", "+fixed"} {
		if !strings.Contains(diff, want) {
			t.Errorf("diff missing %q:\n%s", want, diff)
		}
	}

	if err := sb.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if _, err := os.Stat(sb.Path()); !os.IsNotExist(err) {
		t.Errorf("sandbox dir still exists after Cleanup: %v", err)
	}
}

func TestCreateEmptySandboxTracksNewFiles(t *testing.T) {
	sb, err := sandbox.Create("")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer sb.Cleanup()

	diff, err := sb.Diff()
	if err != nil {
		t.Fatalf("Diff: %v", err)
	}
	if diff != "" {
		t.Errorf("empty untouched sandbox diff = %q, want empty", diff)
	}

	if err := os.WriteFile(filepath.Join(sb.Path(), "out.txt"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	diff, err = sb.Diff()
	if err != nil {
		t.Fatalf("Diff: %v", err)
	}
	if !strings.Contains(diff, "+hi") {
		t.Errorf("diff missing added file content:\n%s", diff)
	}
}

func TestCreateRejectsSymlinks(t *testing.T) {
	src := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(src, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := sandbox.Create(src); err == nil {
		t.Fatal("Create succeeded with symlink fixture, want error")
	}
}
