package contextdocs_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/headwayio/fulcrum-cli/internal/contextdocs"
)

func write(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func config(t *testing.T, json string) *contextdocs.Config {
	t.Helper()
	file := filepath.Join(t.TempDir(), contextdocs.ConfigFile)
	write(t, filepath.Dir(file), contextdocs.ConfigFile, json)
	cfg, err := contextdocs.LoadConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestLoadConfigReadsPathsTitlesAndProject(t *testing.T) {
	cfg := config(t, `{"project": 44, "documents": ["CLAUDE.md", {"path": "./AGENTS.md", "title": "Agent rules"}, "docs/**/*.md"]}`)

	if cfg.Project != "44" {
		t.Fatalf("project = %q", cfg.Project)
	}
	want := []contextdocs.Entry{{Pattern: "CLAUDE.md"}, {Pattern: "AGENTS.md", Title: "Agent rules"}, {Pattern: "docs/**/*.md"}}
	if len(cfg.Documents) != len(want) {
		t.Fatalf("documents = %+v", cfg.Documents)
	}
	for i := range want {
		if cfg.Documents[i] != want[i] {
			t.Fatalf("documents[%d] = %+v, want %+v", i, cfg.Documents[i], want[i])
		}
	}
}

func TestLoadConfigRefusesWhatWouldGoWrong(t *testing.T) {
	cases := map[string]string{
		`{"documents": []}`:                                    "lists no documents",
		`{"documents": ["../secrets.md"]}`:                     "leaves the repository",
		`{"documents": ["/etc/passwd"]}`:                       "relative to the repository root",
		`{"documents": [{"path": "docs/*.md", "title": "X"}]}`: "a title names one file",
		`{"documents": ["A.md"], "extra": 1}`:                  "unknown field",
	}
	for body, want := range cases {
		file := filepath.Join(t.TempDir(), contextdocs.ConfigFile)
		write(t, filepath.Dir(file), contextdocs.ConfigFile, body)
		if _, err := contextdocs.LoadConfig(file); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", body, err, want)
		}
	}
	if _, err := contextdocs.LoadConfig(filepath.Join(t.TempDir(), contextdocs.ConfigFile)); err == nil ||
		!strings.Contains(err.Error(), "create it") {
		t.Errorf("missing config: err = %v", err)
	}
}

func TestCollectExpandsGlobsOnceEachAndSkipsDependencyTrees(t *testing.T) {
	root := t.TempDir()
	write(t, root, "CLAUDE.md", "# Rules\n")
	write(t, root, "docs/a.md", "a")
	write(t, root, "docs/decisions/0001-weekly.md", "b")
	write(t, root, "docs/notes.txt", "c")
	write(t, root, "node_modules/pkg/README.md", "no")
	write(t, root, ".fulcrum/context/x.md", "no")

	files, err := contextdocs.Collect(root, config(t,
		`{"documents": ["CLAUDE.md", "docs/**/*.md", "**/*.md", {"path": "docs/a.md", "title": "Alpha"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range files {
		got = append(got, f.Path+"="+f.Title)
	}
	want := "CLAUDE.md= docs/a.md=Alpha docs/decisions/0001-weekly.md="
	if strings.Join(got, " ") != want {
		t.Fatalf("got %v, want %s", got, want)
	}
}

func TestCollectRefusesMissingOversizedAndBinaryFiles(t *testing.T) {
	root := t.TempDir()
	write(t, root, "big.md", strings.Repeat("a", contextdocs.MaxDocumentBytes+1))
	write(t, root, "bin.md", "\xff\xfe")

	for body, want := range map[string]string{
		`{"documents": ["missing.md"]}`: "not a file in this checkout",
		`{"documents": ["docs/*.md"]}`:  "matches no files",
		`{"documents": ["big.md"]}`:     "at most 512 KB",
		`{"documents": ["bin.md"]}`:     "not UTF-8",
	} {
		if _, err := contextdocs.Collect(root, config(t, body)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", body, err, want)
		}
	}
}

func TestRenderedFileParsesBackWithTheServersDigest(t *testing.T) {
	content := "# Deploys\n\nPush to main.\n"
	raw := contextdocs.Render(44, "deploys", "Deploys", "fulcrum", 3, contextdocs.Digest(content), content)

	local := contextdocs.Parse(string(raw))
	if !local.Pulled || local.Slug != "deploys" || local.Project != "44" || local.Version != 3 || local.Source != "fulcrum" {
		t.Fatalf("parsed %+v", local)
	}
	if local.Body != content || local.Edited() {
		t.Fatalf("body %q edited=%v", local.Body, local.Edited())
	}

	local.Body += "Tag releases.\n"
	if !local.Edited() {
		t.Fatal("an edited body should read as edited")
	}
}

func TestAHandWrittenFileIsNotAPulledOne(t *testing.T) {
	local := contextdocs.Parse("---\nname: x\n---\n\nbody")
	if local.Pulled || local.Edited() || !strings.HasPrefix(local.Body, "---") {
		t.Fatalf("parsed %+v", local)
	}
}

func TestRepositoryNameFromEitherRemoteForm(t *testing.T) {
	for remote, want := range map[string]string{
		"git@github.com:acme/web.git":        "acme/web",
		"https://github.com/acme/web":        "acme/web",
		"https://github.com/acme/web.git/":   "acme/web",
		"ssh://git@gitlab.com/group/sub/app": "sub/app",
	} {
		if got := contextdocs.RepositoryName(remote); got != want {
			t.Errorf("%s → %q, want %q", remote, got, want)
		}
	}
}
