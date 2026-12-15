package contextdocs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func put(t *testing.T, root, rel, content string) string {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return full
}

func stat(t *testing.T, file string) os.FileInfo {
	t.Helper()
	info, err := os.Lstat(file)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

// The read is bound to the file that was checked. A file put in its place
// after the check — a link into .git is the one that matters, since the root
// handle follows a link that stays inside — is refused, not read.
func TestTheReadRefusesAFileSwappedInAfterTheCheck(t *testing.T) {
	root := t.TempDir()
	checked := stat(t, put(t, root, "docs/a.md", "what was checked\n"))
	put(t, root, ".git/config", "do-not-send\n")

	inside, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer inside.Close()

	content, err := readChecked(inside, "docs/a.md", filepath.Join("docs", "a.md"), checked)
	if err != nil || string(content) != "what was checked\n" {
		t.Fatalf("the checked file itself: %q %v", content, err)
	}

	// The swap: docs/a.md becomes a link to .git/config.
	if err := os.Remove(filepath.Join(root, "docs", "a.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", ".git", "config"), filepath.Join(root, "docs", "a.md")); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	content, err = readChecked(inside, "docs/a.md", filepath.Join("docs", "a.md"), checked)
	if err == nil || !strings.Contains(err.Error(), "was replaced by another file while it was being read") {
		t.Fatalf("after the swap: err = %v, content = %q", err, content)
	}
}

// The root handle is what keeps the read inside the repository: a path that
// has become a link out of it is refused by the handle, whatever was checked.
// This fails if the read goes back to a plain os.ReadFile.
func TestTheReadNeverLeavesTheRepository(t *testing.T) {
	outside := t.TempDir()
	secret := put(t, outside, "secret.md", "do-not-send\n")

	root := t.TempDir()
	if err := os.Symlink(secret, filepath.Join(root, "a.md")); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	inside, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer inside.Close()

	// Even told the outside file is the one that was checked, it is not read.
	content, err := readChecked(inside, "a.md", "a.md", stat(t, secret))
	if err == nil || strings.Contains(string(content), "do-not-send") {
		t.Fatalf("read through a link out of the repository: %q %v", content, err)
	}
}

// A never-mirrored directory is found by asking the file system whether two
// names are one thing, not only by comparing spellings: only the file system
// knows every spelling it folds together. Linux folds none, so the test
// makes two names for one file with a hard link.
func TestASkippedDirectoryIsFoundByIdentityAsWellAsByName(t *testing.T) {
	root := t.TempDir()
	put(t, root, "docs/held-back", "x")
	put(t, root, "docs/other.md", "y")
	if err := os.Link(filepath.Join(root, "docs", "held-back"), filepath.Join(root, "docs", "alias.md")); err != nil {
		t.Skipf("no hard links here: %v", err)
	}
	names := []string{"held-back"}

	for within, want := range map[string]string{
		"docs/alias.md":       "held-back", // another name for the same thing
		"docs/Held-Back":      "held-back", // by name, folding case
		"docs/held-back/x.md": "held-back", // inside it
		"docs/other.md":       "",
	} {
		name, skipped := skippedAncestor(root, filepath.FromSlash(within), names)
		if name != want || skipped != (want != "") {
			t.Errorf("%s: got %q %v, want %q", within, name, skipped, want)
		}
	}
}
