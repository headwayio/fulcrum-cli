package contextdocs_test

import (
	"os"
	"os/exec"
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
		// Listing a file by name gets the refusals a glob gets from the walk:
		// .git/config can hold the CI job's token.
		`{"documents": [".git/config"]}`:                "inside .git, which is never mirrored",
		`{"documents": ["sub/.git/config"]}`:            "inside .git, which is never mirrored",
		`{"documents": [".fulcrum/context/notes.md"]}`:  "inside .fulcrum, which is never mirrored",
		`{"documents": ["node_modules/pkg/README.md"]}`: "inside node_modules, which is never mirrored",
		`{"documents": ["docs/**.md"]}`:                 "** must be a whole path segment",
		`{"documents": ["docs/[a.md"]}`:                 "not a glob this client can read",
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

// symlink makes a link or skips the test where the platform will not.
func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
}

func paths(files []contextdocs.File) string {
	var got []string
	for _, f := range files {
		got = append(got, f.Path)
	}
	return strings.Join(got, " ")
}

// The blocker: a committed symbolic link listed by its exact path used to be
// followed wherever it led, so a link to /proc/self/environ published the CI
// job's environment — token included — as a context document.
func TestCollectRefusesALinkThatLeavesTheRepository(t *testing.T) {
	outside := t.TempDir()
	write(t, outside, "secret.md", "FULCRUM_API_TOKEN=do-not-send\n")

	root := t.TempDir()
	write(t, root, "CLAUDE.md", "# Rules\n")
	symlink(t, filepath.Join(outside, "secret.md"), filepath.Join(root, "docs", "setup.md"))
	symlink(t, outside, filepath.Join(root, "linked"))

	for body, want := range map[string]string{
		// the file itself is a link out
		`{"documents": ["docs/setup.md"]}`: "docs/setup.md is a symbolic link out of the repository",
		// a directory on the way is a link out
		`{"documents": ["linked/secret.md"]}`: "linked/secret.md is a symbolic link out of the repository",
		// a good file beside it does not let it through
		`{"documents": ["CLAUDE.md", "docs/setup.md"]}`: "docs/setup.md is a symbolic link out of the repository",
	} {
		files, err := contextdocs.Collect(root, config(t, body))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", body, err, want)
		}
		for _, f := range files {
			if strings.Contains(f.Content, "do-not-send") {
				t.Errorf("%s: read the file outside the repository", body)
			}
		}
	}
}

func TestCollectRefusesALinkIntoVersionControl(t *testing.T) {
	root := t.TempDir()
	write(t, root, ".git/config", "[http]\n\textraheader = AUTHORIZATION: basic do-not-send\n")
	symlink(t, filepath.Join(".git", "config"), filepath.Join(root, "notes.md"))
	symlink(t, ".git", filepath.Join(root, "meta"))

	for body, want := range map[string]string{
		`{"documents": ["notes.md"]}`:    "notes.md is a symbolic link into .git, which is never mirrored",
		`{"documents": ["meta/config"]}`: "meta/config is a symbolic link into .git, which is never mirrored",
	} {
		if _, err := contextdocs.Collect(root, config(t, body)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", body, err, want)
		}
	}
}

// On the file system a Mac uses by default, .GIT/config is .git/config. A
// case-sensitive lookup let it through there, by name and through a link,
// with the built binary. The names are compared without regard to case on
// every file system, so this test says the same thing on Linux, where .GIT
// is a directory of its own.
func TestTheNeverMirroredDirectoriesAreRefusedHoweverTheyAreSpelled(t *testing.T) {
	for _, listed := range []string{".GIT/config", ".Git/config", "sub/.GIT/config", ".FULCRUM/context/a.md", "Node_Modules/dep/README.md", "docs/VENDOR/a.md"} {
		file := filepath.Join(t.TempDir(), contextdocs.ConfigFile)
		write(t, filepath.Dir(file), contextdocs.ConfigFile, `{"documents": ["`+listed+`"]}`)
		if _, err := contextdocs.LoadConfig(file); err == nil || !strings.Contains(err.Error(), "which is never mirrored") {
			t.Errorf("%s listed by name: err = %v, want a refusal", listed, err)
		}
	}

	root := t.TempDir()
	write(t, root, ".GIT/config", "[http]\n\textraheader = AUTHORIZATION: basic do-not-send\n")
	write(t, root, "docs/a.md", "a")
	symlink(t, filepath.Join(".GIT", "config"), filepath.Join(root, "gitcase.md"))
	symlink(t, ".GIT", filepath.Join(root, "meta"))

	for body, want := range map[string]string{
		`{"documents": ["gitcase.md"]}`:              "gitcase.md is a symbolic link into .git, which is never mirrored",
		`{"documents": ["meta/config"]}`:             "meta/config is a symbolic link into .git, which is never mirrored",
		`{"documents": ["docs/a.md", "gitcase.md"]}`: "gitcase.md is a symbolic link into .git, which is never mirrored",
	} {
		files, err := contextdocs.Collect(root, config(t, body))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", body, err, want)
		}
		for _, f := range files {
			if strings.Contains(f.Content, "do-not-send") {
				t.Errorf("%s: read the file in .GIT", body)
			}
		}
	}
}

// A glob leaves them out however they are spelled too, from the disk walk
// and from what git tracks.
func TestAGlobSkipsTheNeverMirroredDirectoriesHoweverTheyAreSpelled(t *testing.T) {
	root := t.TempDir()
	write(t, root, "docs/a.md", "a")
	write(t, root, "Vendor/dep/README.md", "a dependency")
	write(t, root, "web/Node_Modules/dep/README.md", "a dependency")

	files, err := contextdocs.Collect(root, config(t, `{"documents": ["**/*.md"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := paths(files); got != "docs/a.md" {
		t.Fatalf("disk walk: got %q, want docs/a.md only", got)
	}

	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git here")
	}
	git(t, root, "init", "-q")
	git(t, root, "add", ".")
	files, err = contextdocs.Collect(root, config(t, `{"documents": ["**/*.md"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := paths(files); got != "docs/a.md" {
		t.Fatalf("tracked files: got %q, want docs/a.md only", got)
	}
}

// The walk does not go into one at all: a dependency tree can be very large,
// and here it cannot even be read.
func TestTheDiskWalkDoesNotEnterANeverMirroredDirectory(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can read every directory")
	}
	root := t.TempDir()
	write(t, root, "docs/a.md", "a")
	write(t, root, "Node_Modules/dep/README.md", "a dependency")
	locked := filepath.Join(root, "Node_Modules")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o755) })

	files, err := contextdocs.Collect(root, config(t, `{"documents": ["**/*.md"]}`))
	if err != nil || paths(files) != "docs/a.md" {
		t.Fatalf("got %v %q, want docs/a.md and no attempt to read Node_Modules", err, paths(files))
	}
}

// A slim CI image can hold a checkout and no git. A glob there used to fall
// back to every file on disk, ignored and untracked ones included, against
// "a glob matches the files git tracks". It stops instead; a file listed by
// name needs no git and still goes.
func TestAGlobInARepositoryWithNoGitToAskStops(t *testing.T) {
	root := t.TempDir()
	write(t, root, ".git/HEAD", "ref: refs/heads/main\n")
	write(t, root, ".gitignore", "*.local.md\n")
	write(t, root, "docs/a.md", "tracked")
	write(t, root, "docs/secrets.local.md", "ignored: do-not-send")
	write(t, root, "docs/sub/b.md", "b")

	t.Setenv("PATH", t.TempDir()) // no git, no anything

	for _, from := range []string{root, filepath.Join(root, "docs")} {
		files, err := contextdocs.Collect(from, config(t, `{"documents": ["**/*.md"]}`))
		if err == nil || !strings.Contains(err.Error(), "git is needed to tell which files are tracked") {
			t.Fatalf("from %s: err = %v, files = %q; want a stop", from, err, paths(files))
		}
	}

	files, err := contextdocs.Collect(root, config(t, `{"documents": ["docs/a.md"]}`))
	if err != nil || paths(files) != "docs/a.md" {
		t.Fatalf("a file listed by name: %v %q", err, paths(files))
	}
}

// Outside a repository there is nothing to ask git, with or without it, and
// a glob takes the files on disk as before.
func TestAGlobOutsideARepositoryNeedsNoGit(t *testing.T) {
	root := t.TempDir()
	for dir := root; ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			t.Skipf("the temporary directory is inside a repository (%s)", dir)
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	write(t, root, "docs/a.md", "a")
	write(t, root, "docs/b.md", "b")

	t.Setenv("PATH", t.TempDir())

	files, err := contextdocs.Collect(root, config(t, `{"documents": ["docs/*.md"]}`))
	if err != nil || paths(files) != "docs/a.md docs/b.md" {
		t.Fatalf("got %v %q", err, paths(files))
	}
}

// A link that stays inside the repository is an ordinary way to keep one
// file under two names, and still works when it is listed by name. A glob
// never takes a link, wherever it leads.
func TestCollectFollowsALinkInsideTheRepositoryOnlyWhenNamed(t *testing.T) {
	outside := t.TempDir()
	write(t, outside, "secret.md", "do-not-send\n")

	root := t.TempDir()
	write(t, root, "CLAUDE.md", "# Rules\n")
	write(t, root, "docs/a.md", "a")
	symlink(t, "CLAUDE.md", filepath.Join(root, "AGENTS.md"))
	symlink(t, filepath.Join(outside, "secret.md"), filepath.Join(root, "docs", "leak.md"))
	symlink(t, filepath.Join("..", "CLAUDE.md"), filepath.Join(root, "docs", "rules.md"))

	files, err := contextdocs.Collect(root, config(t, `{"documents": ["AGENTS.md", "docs/*.md", "**/*.md"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := paths(files); got != "AGENTS.md docs/a.md CLAUDE.md" {
		t.Fatalf("got %q", got)
	}
	if files[0].Content != "# Rules\n" {
		t.Fatalf("AGENTS.md content = %q", files[0].Content)
	}
}

// A wildcard does not match a hidden name, so "config/*" cannot pick up
// config/.env; a pattern that spells the dot out still reaches it.
func TestAGlobLeavesHiddenFilesUnlessThePatternNamesThem(t *testing.T) {
	root := t.TempDir()
	write(t, root, "config/app.md", "a")
	write(t, root, "config/.env", "SECRET=do-not-send\n")
	write(t, root, "config/.private/keys.md", "do-not-send")
	write(t, root, ".github/pull_request_template.md", "template")
	write(t, root, ".env", "SECRET=do-not-send\n")
	write(t, root, "docs/guide.md", "g")

	for body, want := range map[string]string{
		`{"documents": ["config/*"]}`:                 "config/app.md",
		`{"documents": ["config/**"]}`:                "config/app.md",
		`{"documents": ["**"]}`:                       "config/app.md docs/guide.md",
		`{"documents": ["**/*.md"]}`:                  "config/app.md docs/guide.md",
		`{"documents": ["*/*.md"]}`:                   "config/app.md docs/guide.md",
		`{"documents": ["docs/[a-h]*.md"]}`:           "docs/guide.md",
		`{"documents": [".github/*.md"]}`:             ".github/pull_request_template.md",
		`{"documents": [".github/**"]}`:               ".github/pull_request_template.md",
		`{"documents": ["config/.private/*.md"]}`:     "config/.private/keys.md",
		`{"documents": ["docs/guide.md", ".env"]}`:    "docs/guide.md .env",
		`{"documents": ["config/.e*", "docs/*.md"]}`:  "config/.env docs/guide.md",
		`{"documents": ["docs/**/guide.md"]}`:         "docs/guide.md",
		`{"documents": ["**/guide.md", "**/app.md"]}`: "docs/guide.md config/app.md",
	} {
		files, err := contextdocs.Collect(root, config(t, body))
		if err != nil {
			t.Errorf("%s: %v", body, err)
			continue
		}
		if got := paths(files); got != want {
			t.Errorf("%s: got %q, want %q", body, got, want)
		}
	}

	for _, body := range []string{`{"documents": ["config/*.env"]}`, `{"documents": ["config/?env"]}`, `{"documents": ["*/keys.md"]}`} {
		if _, err := contextdocs.Collect(root, config(t, body)); err == nil || !strings.Contains(err.Error(), "matches no files") {
			t.Errorf("%s: err = %v, want no match", body, err)
		}
	}
}

func git(t *testing.T, root string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	// The developer's own git configuration has no say in what this test sees.
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// In a git repository a glob matches what git tracks: an ignored .env, a
// build artifact or a scratch file sitting in the checkout is not sent, even
// by a `--yes` push nobody reads the list of.
func TestAGlobMatchesOnlyWhatGitTracks(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git here")
	}
	root := t.TempDir()
	git(t, root, "init", "-q")
	write(t, root, ".gitignore", "build/\n*.local.md\n")
	write(t, root, "docs/a.md", "a")
	write(t, root, "docs/deleted.md", "tracked, then removed from disk")
	write(t, root, "docs/scratch.md", "untracked")
	write(t, root, "docs/notes.local.md", "ignored")
	write(t, root, "build/out.md", "ignored")
	write(t, root, "vendor/dep/README.md", "tracked, but a dependency")
	git(t, root, "add", ".gitignore", "docs/a.md", "docs/deleted.md", "vendor/dep/README.md")
	if err := os.Remove(filepath.Join(root, "docs", "deleted.md")); err != nil {
		t.Fatal(err)
	}

	files, err := contextdocs.Collect(root, config(t, `{"documents": ["**/*.md"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := paths(files); got != "docs/a.md" {
		t.Fatalf("got %q, want only the tracked file", got)
	}

	// From a subdirectory, paths are relative to the directory pushed from.
	files, err = contextdocs.Collect(filepath.Join(root, "docs"), config(t, `{"documents": ["*.md"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := paths(files); got != "a.md" {
		t.Fatalf("from docs/: got %q", got)
	}

	// A file named exactly is the author's own choice, tracked or not.
	files, err = contextdocs.Collect(root, config(t, `{"documents": ["docs/scratch.md"]}`))
	if err != nil || paths(files) != "docs/scratch.md" {
		t.Fatalf("exact path: %v %q", err, paths(files))
	}

	if _, err := contextdocs.Collect(root, config(t, `{"documents": ["build/*.md"]}`)); err == nil ||
		!strings.Contains(err.Error(), "matches no files") {
		t.Fatalf("an ignored directory: err = %v", err)
	}
}

func TestSafeSlugTakesWhatTheServerMakesAndNothingThatLeavesTheDirectory(t *testing.T) {
	for _, slug := range []string{"deploys", "project-digest", "snake_case-rules", "deploy_notes", "_drafts", "2026-plan"} {
		if !contextdocs.SafeSlug(slug) {
			t.Errorf("%q should be a usable slug", slug)
		}
	}
	for _, slug := range []string{"", "..", "../x", "a/b", `a\b`, ".hidden", "-flag", "Caps", "a.b", "a b"} {
		if contextdocs.SafeSlug(slug) {
			t.Errorf("%q must not become a filename", slug)
		}
	}
}

// A document on disk is whole or absent: the write goes beside the file and
// is renamed over it, and leaves nothing behind that a pull would read.
func TestWriteReplacesTheFileWholeAndLeavesNoTemporary(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "deploys.md")

	for _, body := range []string{"first\n", "second, longer than the first\n", "3\n"} {
		if err := contextdocs.Write(file, []byte(body)); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(file)
		if err != nil || string(raw) != body {
			t.Fatalf("read back %q, %v; want %q", raw, err, body)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "deploys.md" {
		t.Fatalf("left behind: %v", entries)
	}
	if info, _ := os.Stat(file); info.Mode().Perm()&0o600 != 0o600 {
		t.Fatalf("mode = %v", info.Mode())
	}

	if err := contextdocs.Write(filepath.Join(dir, "missing", "x.md"), []byte("x")); err == nil {
		t.Fatal("a write into a directory that does not exist should fail, not create it")
	}
}
