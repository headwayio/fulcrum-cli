package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The scripts in testdata always inject an environment, and the real binary
// never does (cmd/fulcrum builds an App with no Getenv). `docs push` once
// handed that nil field straight to the code that reads GITHUB_REPOSITORY,
// so it passed every script and crashed on every real run. This drives the
// command the way main() does.
func TestDocsPushRunsTheWayTheBinaryBuildsTheApp(t *testing.T) {
	// Nothing here may read or write the developer's own configuration.
	t.Setenv("FULCRUM_CONFIG_DIR", t.TempDir())
	t.Setenv("FULCRUM_NO_KEYCHAIN", "1")
	t.Setenv("FULCRUM_API_TOKEN", "")
	t.Setenv("FULCRUM_URL", "")
	t.Setenv("GITHUB_REPOSITORY", "acme/web")
	t.Setenv("GITHUB_SHA", "abc1234def5678")

	dir := t.TempDir()
	for name, content := range map[string]string{
		".fulcrum-docs.json": `{"project": 1, "documents": ["CLAUDE.md"]}`,
		"CLAUDE.md":          "# Rules\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	var stdout, stderr bytes.Buffer
	app := &App{Stdout: &stdout, Stderr: &stderr, Stdin: strings.NewReader(""), Version: "test"}
	code := app.Main([]string{"docs", "push", "--dry-run", "--dir", dir})

	if code != ExitOK {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	// The repository and commit came from the process environment, as in CI.
	if !strings.Contains(stdout.String(), "Mirror 1 files from acme/web @ abc1234def") {
		t.Errorf("stdout:\n%s", stdout.String())
	}
}
