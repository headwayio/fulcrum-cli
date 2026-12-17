package contextdocs

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/headwayio/fulcrum-cli/internal/skillmd"
)

// Dir is where pulled documents live in a checkout, inside the gitignored
// .fulcrum directory: they are the agency's internal knowledge, and the
// repository may well be the client's.
const Dir = "context"

// Marker identifies a file this client wrote, so a pull only ever replaces or
// removes its own files — never one a developer created by hand to propose a
// new document.
const Marker = "context-document"

// Local is a pulled document as it sits on disk.
type Local struct {
	Pulled  bool // carries the Marker: written by a pull
	Project string
	Slug    string
	Title   string
	Source  string
	Version int
	Digest  string // the server's digest when it was pulled
	Body    string
}

// Edited reports whether the body moved since it was pulled.
func (l *Local) Edited() bool { return l.Pulled && Digest(l.Body) != l.Digest }

// Digest is the server's identity for a document's content.
func Digest(content string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
}

// The server builds a slug with Rails' parameterize, which keeps underscores
// (a document titled "snake_case rules" is snake_case-rules), so they are
// allowed here too. Still no dot, no separator and nothing empty: the slug
// becomes a filename.
var safeSlug = regexp.MustCompile(`^[a-z0-9_][a-z0-9_-]*$`)

// SafeSlug guards the filename a slug becomes.
func SafeSlug(slug string) bool { return safeSlug.MatchString(slug) }

// Render is a pulled document's file: a small frontmatter, a blank line, then
// the content byte for byte, so the body's digest is the server's digest.
func Render(projectID int64, slug, title, source string, version int, digest, content string) []byte {
	var b strings.Builder
	b.WriteString("---\n")
	fmt.Fprintf(&b, "fulcrum: %s\n", Marker)
	fmt.Fprintf(&b, "project: %d\n", projectID)
	fmt.Fprintf(&b, "slug: %s\n", slug)
	fmt.Fprintf(&b, "title: %s\n", strings.ReplaceAll(title, "\n", " "))
	fmt.Fprintf(&b, "source: %s\n", source)
	fmt.Fprintf(&b, "version: %d\n", version)
	fmt.Fprintf(&b, "digest: %s\n", digest)
	b.WriteString("---\n\n")
	b.WriteString(content)
	return []byte(b.String())
}

// Parse reads a file in the shape Render writes. A file without the marker is
// returned with Pulled false and the whole file as its body.
func Parse(raw string) *Local {
	frontmatter, body, ok := skillmd.Split(raw)
	if !ok || skillmd.Field(frontmatter, "fulcrum") != Marker {
		return &Local{Body: raw}
	}
	version, _ := strconv.Atoi(skillmd.Field(frontmatter, "version"))
	return &Local{
		Pulled:  true,
		Project: skillmd.Field(frontmatter, "project"),
		Slug:    skillmd.Field(frontmatter, "slug"),
		Title:   skillmd.Field(frontmatter, "title"),
		Source:  skillmd.Field(frontmatter, "source"),
		Version: version,
		Digest:  skillmd.Field(frontmatter, "digest"),
		Body:    body,
	}
}

// Read loads one file.
func Read(file string) (*Local, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	return Parse(string(raw)), nil
}

// Write puts a pulled document on disk whole or not at all: a temporary file
// in the same directory, then a rename over the destination. A write cut
// short would otherwise leave a body that no longer matches its frontmatter
// digest — a file that reads as "edited here", is never repaired by a later
// pull, and that `docs propose` would send as somebody's edit.
//
// The temporary name has no .md suffix, so a pull never mistakes one left by
// a crash for a document.
func Write(file string, body []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(file), ".fulcrum-write-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op after a successful rename

	if _, err := tmp.Write(body); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return err
	}
	return os.Rename(tmpName, file)
}

// FirstHeading is a markdown file's natural title.
func FirstHeading(content string) string {
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(line, "# ") {
			return strings.TrimSpace(strings.TrimPrefix(line, "# "))
		}
	}
	return ""
}

// Origin names the repository and commit a push comes from. CI's own
// variables win (GitHub Actions sets both); otherwise git is asked, and a
// checkout git cannot read still pushes, just without a commit.
func Origin(dir string, getenv func(string) string) (repository, commit string) {
	repository = getenv("GITHUB_REPOSITORY")
	commit = getenv("GITHUB_SHA")
	if repository == "" {
		if out, err := exec.Command("git", "-C", dir, "remote", "get-url", "origin").Output(); err == nil {
			repository = RepositoryName(strings.TrimSpace(string(out)))
		}
	}
	if repository == "" {
		if abs, err := filepath.Abs(dir); err == nil {
			repository = filepath.Base(abs)
		}
	}
	if commit == "" {
		if out, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output(); err == nil {
			commit = strings.TrimSpace(string(out))
		}
	}
	return repository, commit
}

// RepositoryName turns a remote URL into owner/name:
// git@github.com:acme/web.git and https://github.com/acme/web both give
// acme/web.
func RepositoryName(remote string) string {
	remote = strings.TrimSuffix(strings.TrimSuffix(remote, "/"), ".git")
	if i := strings.Index(remote, "://"); i >= 0 {
		remote = remote[i+3:]
		if slash := strings.Index(remote, "/"); slash >= 0 {
			remote = remote[slash+1:]
		}
	} else if colon := strings.Index(remote, ":"); colon >= 0 {
		remote = remote[colon+1:]
	}
	parts := strings.Split(remote, "/")
	if len(parts) >= 2 {
		return parts[len(parts)-2] + "/" + parts[len(parts)-1]
	}
	return remote
}
