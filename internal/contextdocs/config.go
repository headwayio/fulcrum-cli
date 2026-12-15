// Package contextdocs is the checkout's side of a project's shared context
// documents (FULC-120): which repository files a CI push mirrors into the
// project's Context tab, and the on-disk shape of the documents a developer
// pulls down to read and propose edits to.
//
// ONE SOURCE PER DOCUMENT is the rule this package serves. A file listed in
// the config is edited in the repository and only ever pushed; a document
// written in Fulcrum is only ever proposed back, never written. Nothing here
// syncs both ways.
package contextdocs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"
)

// ConfigFile lives at the repository root and is committed. It cannot live in
// .fulcrum/: `fulcrum context` gitignores that whole directory (it carries a
// priced backlog), and git cannot re-include a file under an ignored one.
const ConfigFile = ".fulcrum-docs.json"

// The server's own limits, checked here so a push fails before it sends
// anything rather than halfway through a CI job.
const (
	MaxDocumentBytes = 512 * 1024
	MaxDocuments     = 200
)

// Config names the files to mirror. Project is optional: an id or name, so a
// CI job needs no flag and no linked checkout.
type Config struct {
	Project   string
	Documents []Entry
}

// Entry is one path or glob, with an optional title for an exact path.
// `**` as a whole path segment spans directories; `*`, `?` and `[…]` stay
// within one. See matchGlob for what a wildcard refuses to match.
type Entry struct {
	Pattern string
	Title   string
}

// File is one repository file ready to send.
type File struct {
	Path    string
	Title   string
	Content string
}

// LoadConfig reads and validates the config file.
func LoadConfig(file string) (*Config, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("no %s — create it to list the files to mirror (see `fulcrum docs push --help`)", filepath.Base(file))
		}
		return nil, err
	}

	var doc struct {
		Project   json.RawMessage   `json:"project"`
		Documents []json.RawMessage `json:"documents"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&doc); err != nil {
		return nil, fmt.Errorf("read %s: %v", filepath.Base(file), err)
	}

	config := &Config{}
	if len(doc.Project) > 0 && string(doc.Project) != "null" {
		var asString string
		var asNumber json.Number
		switch {
		case json.Unmarshal(doc.Project, &asString) == nil:
			config.Project = strings.TrimSpace(asString)
		case json.Unmarshal(doc.Project, &asNumber) == nil:
			config.Project = asNumber.String()
		default:
			return nil, fmt.Errorf("%s: project must be an id or a name", filepath.Base(file))
		}
	}

	for i, rawEntry := range doc.Documents {
		var entry Entry
		var asString string
		if json.Unmarshal(rawEntry, &asString) == nil {
			entry.Pattern = asString
		} else {
			var asObject struct {
				Path  string `json:"path"`
				Title string `json:"title"`
			}
			inner := json.NewDecoder(bytes.NewReader(rawEntry))
			inner.DisallowUnknownFields()
			if err := inner.Decode(&asObject); err != nil {
				return nil, fmt.Errorf("%s: documents[%d] must be a path or {\"path\", \"title\"}", filepath.Base(file), i)
			}
			entry = Entry{Pattern: asObject.Path, Title: strings.TrimSpace(asObject.Title)}
		}
		entry.Pattern = strings.TrimPrefix(strings.TrimSpace(filepath.ToSlash(entry.Pattern)), "./")
		if err := validPattern(entry.Pattern); err != nil {
			return nil, fmt.Errorf("%s: documents[%d]: %v", filepath.Base(file), i, err)
		}
		if entry.Title != "" && hasMeta(entry.Pattern) {
			return nil, fmt.Errorf("%s: documents[%d]: a title names one file, not a glob", filepath.Base(file), i)
		}
		config.Documents = append(config.Documents, entry)
	}
	if len(config.Documents) == 0 {
		return nil, fmt.Errorf("%s lists no documents", filepath.Base(file))
	}
	return config, nil
}

// validPattern refuses a path that could name something outside the
// repository's own files before anything is read: an absolute path, a `..`,
// and any directory this package never mirrors. An exact path gets the same
// refusals a glob gets from the walk, so ".git/config" cannot be listed by
// name any more than "**" can find it.
func validPattern(pattern string) error {
	switch {
	case pattern == "":
		return errors.New("empty path")
	case path.IsAbs(pattern) || filepath.IsAbs(pattern):
		return fmt.Errorf("%q must be relative to the repository root", pattern)
	}
	for _, part := range strings.Split(pattern, "/") {
		if part == ".." {
			return fmt.Errorf("%q leaves the repository", pattern)
		}
		if name, skipped := skippedDir(part); skipped {
			return fmt.Errorf("%q is inside %s, which is never mirrored", pattern, name)
		}
		if part != "**" && strings.Contains(part, "**") {
			return fmt.Errorf("%q: ** must be a whole path segment, as in docs/**/*.md", pattern)
		}
		if _, err := path.Match(part, ""); err != nil {
			return fmt.Errorf("%q is not a glob this client can read", pattern)
		}
	}
	return nil
}

func hasMeta(pattern string) bool { return strings.ContainsAny(pattern, "*?[") }

// skippedDirs are never mirrored, by a glob or by name: version control (its
// config can hold a CI job's token), this client's own state, and dependency
// trees nobody means to mirror.
var skippedDirs = []string{".git", ".fulcrum", "node_modules", "vendor"}

// skippedDir reports which of skippedDirs a path segment names. Case is
// folded: on the file system a Mac uses by default ".GIT" is ".git", and a
// comparison that told the two apart read .GIT/config. Where the file system
// does tell them apart, a directory called "Vendor" is left out as well;
// that is the cheap side to be wrong on.
func skippedDir(segment string) (string, bool) { return nameAmong(segment, skippedDirs) }

func nameAmong(segment string, names []string) (string, bool) {
	for _, name := range names {
		if strings.EqualFold(segment, name) {
			return name, true
		}
	}
	return "", false
}

// Collect resolves the config against a repository root. An exact path that
// does not exist is an error — a listed file that vanished would otherwise be
// archived in Fulcrum without anyone deciding that — and so is a glob that
// matches nothing, or any file the server would refuse.
//
// What it reads is the repository's own files and nothing else, because a CI
// job runs this unattended on whatever was merged:
//
//   - a glob matches only files git tracks, so an ignored .env or a build
//     artifact sitting in the checkout is not sent (outside a git repository
//     there is nothing to ask, and every file on disk is a candidate);
//   - a glob never matches through a symbolic link, and never a hidden name
//     its pattern does not spell out;
//   - every file, however it was named, is read where its symbolic links
//     really lead, and that place must be inside the repository and outside
//     skippedDirs, however the directory's name is spelled. A committed link
//     to /proc/self/environ would otherwise publish the job's environment,
//     token included.
func Collect(root string, config *Config) ([]File, error) {
	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	realRoot, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return nil, fmt.Errorf("%s is not a directory this client can read: %v", root, err)
	}
	inside, err := os.OpenRoot(realRoot)
	if err != nil {
		return nil, fmt.Errorf("%s is not a directory this client can read: %v", root, err)
	}
	defer inside.Close()

	var listed []string
	candidates := func() ([]string, error) {
		if listed != nil {
			return listed, nil
		}
		files, err := candidateFiles(realRoot)
		if err != nil {
			return nil, err
		}
		listed = append([]string{}, files...)
		return listed, nil
	}

	titles := map[string]string{}
	var order []string
	for _, entry := range config.Documents {
		var matches []string
		if hasMeta(entry.Pattern) {
			files, err := candidates()
			if err != nil {
				return nil, err
			}
			for _, rel := range files {
				if !matchGlob(entry.Pattern, rel) {
					continue
				}
				// Lstat, not Stat: a glob takes files, never what a link points at.
				if info, err := os.Lstat(filepath.Join(realRoot, filepath.FromSlash(rel))); err == nil && info.Mode().IsRegular() {
					matches = append(matches, rel)
				}
			}
			if len(matches) == 0 {
				return nil, fmt.Errorf("%s matches no files", entry.Pattern)
			}
			sort.Strings(matches)
		} else {
			matches = []string{entry.Pattern}
		}
		for _, rel := range matches {
			if _, seen := titles[rel]; !seen {
				order = append(order, rel)
				titles[rel] = ""
			}
			if entry.Title != "" {
				titles[rel] = entry.Title
			}
		}
	}

	if len(order) > MaxDocuments {
		return nil, fmt.Errorf("%d files match; Fulcrum takes at most %d in one push", len(order), MaxDocuments)
	}

	files := make([]File, 0, len(order))
	for _, rel := range order {
		within, checked, err := realPath(realRoot, rel)
		if err != nil {
			return nil, err
		}
		content, err := readChecked(inside, rel, within, checked)
		if err != nil {
			return nil, err
		}
		if !utf8.Valid(content) {
			return nil, fmt.Errorf("%s is not UTF-8 text", rel)
		}
		files = append(files, File{Path: rel, Title: titles[rel], Content: string(content)})
	}
	return files, nil
}

// realPath follows every symbolic link in a listed path and returns where the
// file really is, relative to the repository root, and what was found there.
// A link may point at another file in the repository (AGENTS.md → CLAUDE.md
// is common); one that leads out of it, or into a directory that is never
// mirrored, is refused by name so the person who listed it learns why.
func realPath(realRoot, rel string) (string, fs.FileInfo, error) {
	notAFile := fmt.Errorf("%s is listed but is not a file in this checkout", rel)

	resolved, err := filepath.EvalSymlinks(filepath.Join(realRoot, filepath.FromSlash(rel)))
	if err != nil {
		return "", nil, notAFile
	}
	within, err := filepath.Rel(realRoot, resolved)
	if err != nil || within == ".." || strings.HasPrefix(within, ".."+string(filepath.Separator)) || filepath.IsAbs(within) {
		return "", nil, fmt.Errorf("%s is a symbolic link out of the repository; only files inside it are mirrored", rel)
	}
	if name, skipped := skippedAncestor(realRoot, within, skippedDirs); skipped {
		if filepath.ToSlash(within) == path.Clean(rel) {
			return "", nil, fmt.Errorf("%s is inside %s, which is never mirrored", rel, name)
		}
		return "", nil, fmt.Errorf("%s is a symbolic link into %s, which is never mirrored", rel, name)
	}
	info, err := os.Lstat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return "", nil, notAFile
	}
	return within, info, nil
}

// skippedAncestor reports which of names a resolved path lies in, or is.
//
// It asks by name first, folding case. Then it asks the file system: is this
// directory the same directory as the ".git" beside it? Only the file system
// knows every spelling it treats as one name. Case is the common one; Unicode
// normalisation and the code points HFS+ ignores are others, and git has had
// to refuse each of them in turn.
func skippedAncestor(realRoot, within string, names []string) (string, bool) {
	dir := realRoot
	for _, part := range strings.Split(filepath.ToSlash(within), "/") {
		if name, skipped := nameAmong(part, names); skipped {
			return name, true
		}
		if here, err := os.Lstat(filepath.Join(dir, part)); err == nil {
			for _, name := range names {
				if other, err := os.Lstat(filepath.Join(dir, name)); err == nil && os.SameFile(here, other) {
					return name, true
				}
			}
		}
		dir = filepath.Join(dir, part)
	}
	return "", false
}

// readChecked reads a file through the root handle, and only if it is the
// file realPath looked at.
//
// The handle refuses to leave the repository whatever a path component has
// become since the check. It still follows a link that stays inside, so a
// link into .git swapped in after the check would be followed; comparing the
// opened file with the checked one refuses that, and the bytes then come
// from the handle that was compared. What this does not rule out is a
// checkout rewritten between realPath's own steps, which takes a process
// already running in the job.
func readChecked(inside *os.Root, rel, within string, checked fs.FileInfo) ([]byte, error) {
	tooLarge := func(size int64) error {
		return fmt.Errorf("%s is %d KB; Fulcrum takes at most %d KB per document", rel, size/1024, MaxDocumentBytes/1024)
	}
	file, err := inside.Open(within)
	if err != nil {
		return nil, fmt.Errorf("read %s: %v", rel, err)
	}
	defer file.Close()

	opened, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("read %s: %v", rel, err)
	}
	if !opened.Mode().IsRegular() || !os.SameFile(opened, checked) {
		return nil, fmt.Errorf("%s was replaced by another file while it was being read", rel)
	}
	// The size is asked first so a file far over the limit is refused
	// without being read, and the read stops one byte past the limit in case
	// the file grew.
	if opened.Size() > MaxDocumentBytes {
		return nil, tooLarge(opened.Size())
	}
	content, err := io.ReadAll(io.LimitReader(file, MaxDocumentBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %v", rel, err)
	}
	if len(content) > MaxDocumentBytes {
		return nil, tooLarge(int64(len(content)))
	}
	return content, nil
}

// candidateFiles lists what a glob may match, slash-separated and relative to
// the root: the files git tracks when the root is in a git repository, else
// every regular file on disk. Either way nothing under skippedDirs. In a git
// repository with no git to ask, it is an error: see trackedFiles.
func candidateFiles(root string) ([]string, error) {
	files, tracked, err := trackedFiles(root)
	if err != nil {
		return nil, err
	}
	if !tracked {
		if files, err = filesOnDisk(root); err != nil {
			return nil, err
		}
	}
	kept := files[:0]
	for _, rel := range files {
		if !underSkippedDir(rel) {
			kept = append(kept, rel)
		}
	}
	return kept, nil
}

func underSkippedDir(rel string) bool {
	for _, part := range strings.Split(rel, "/") {
		if _, skipped := skippedDir(part); skipped {
			return true
		}
	}
	return false
}

// trackedFiles asks git for the files it tracks under root. tracked is false
// when root is not in a git repository. Any other failure is an error rather
// than a reason to fall back to the disk: a repository git refuses to read
// (an ownership check, a broken index), or one on a machine with no git at
// all (a slim CI image), must not quietly widen a glob to every file lying
// in the checkout.
func trackedFiles(root string) (files []string, tracked bool, err error) {
	cmd := exec.Command("git", "-C", root, "ls-files", "-z")
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		message := strings.TrimSpace(stderr.String())
		if errors.Is(err, exec.ErrNotFound) {
			if repository := repositoryAbove(root); repository != "" {
				return nil, false, fmt.Errorf("git is needed to tell which files are tracked, and it is not on PATH (%s is a git repository). "+
					"Install git, or list the files by name instead of with a glob", repository)
			}
			return nil, false, nil
		}
		if strings.Contains(message, "not a git repository") {
			return nil, false, nil
		}
		if first, _, _ := strings.Cut(message, "\n"); first != "" {
			message = first
		} else {
			message = err.Error()
		}
		return nil, false, fmt.Errorf("could not list the files git tracks: %s", message)
	}
	for _, name := range strings.Split(string(out), "\x00") {
		if name != "" {
			files = append(files, name)
		}
	}
	return files, true, nil
}

// repositoryAbove returns the nearest directory at or above dir that holds a
// .git entry (a directory, or the file a worktree or submodule has), or "".
func repositoryAbove(dir string) string {
	for {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// filesOnDisk walks the root for regular files. WalkDir does not follow a
// symbolic link to a directory, and a link to a file is not a regular file.
func filesOnDisk(root string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(root, func(full string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if _, skipped := skippedDir(entry.Name()); skipped && full != root {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Type().IsRegular() {
			rel, relErr := filepath.Rel(root, full)
			if relErr != nil {
				return relErr
			}
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	return files, err
}

// matchGlob reports whether a slash-separated path matches a pattern. `**` as
// a whole segment spans zero or more directories; `*`, `?` and `[…]` stay
// within one segment.
//
// As in a shell, a wildcard never matches a name that begins with a dot. A
// hidden file or directory is mirrored only when the pattern spells its dot
// out (".github/*.md"), so "config/*" cannot pick up config/.env.
func matchGlob(pattern, name string) bool {
	return matchSegments(strings.Split(pattern, "/"), strings.Split(name, "/"))
}

func matchSegments(pattern, name []string) bool {
	if len(pattern) == 0 {
		return len(name) == 0
	}
	if pattern[0] == "**" {
		if len(pattern) == 1 {
			// A trailing ** is everything below, hidden names excepted.
			for _, segment := range name {
				if strings.HasPrefix(segment, ".") {
					return false
				}
			}
			return len(name) > 0
		}
		for skipped := 0; skipped <= len(name); skipped++ {
			if matchSegments(pattern[1:], name[skipped:]) {
				return true
			}
			if skipped < len(name) && strings.HasPrefix(name[skipped], ".") {
				return false
			}
		}
		return false
	}
	if len(name) == 0 {
		return false
	}
	if strings.HasPrefix(name[0], ".") && !strings.HasPrefix(pattern[0], ".") {
		return false
	}
	if matched, err := path.Match(pattern[0], name[0]); err != nil || !matched {
		return false
	}
	return matchSegments(pattern[1:], name[1:])
}
