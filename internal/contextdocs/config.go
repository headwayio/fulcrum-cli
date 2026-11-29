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
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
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
// `**` spans directories; `*` and `?` stay within one.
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
	}
	return nil
}

func hasMeta(pattern string) bool { return strings.ContainsAny(pattern, "*?[") }

// skippedDirs are never walked: version control, this client's own state,
// and dependency trees nobody means to mirror.
var skippedDirs = map[string]bool{".git": true, ".fulcrum": true, "node_modules": true, "vendor": true}

// Collect resolves the config against a repository root. An exact path that
// does not exist is an error — a listed file that vanished would otherwise be
// archived in Fulcrum without anyone deciding that — and so is a glob that
// matches nothing, or any file the server would refuse.
func Collect(root string, config *Config) ([]File, error) {
	var walked []string
	walk := func() ([]string, error) {
		if walked != nil {
			return walked, nil
		}
		walked = []string{}
		err := filepath.WalkDir(root, func(full string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if full != root && skippedDirs[entry.Name()] {
					return filepath.SkipDir
				}
				return nil
			}
			if entry.Type().IsRegular() {
				rel, relErr := filepath.Rel(root, full)
				if relErr != nil {
					return relErr
				}
				walked = append(walked, filepath.ToSlash(rel))
			}
			return nil
		})
		return walked, err
	}

	titles := map[string]string{}
	var order []string
	for _, entry := range config.Documents {
		var matches []string
		if hasMeta(entry.Pattern) {
			files, err := walk()
			if err != nil {
				return nil, err
			}
			re := globRegexp(entry.Pattern)
			for _, rel := range files {
				if re.MatchString(rel) {
					matches = append(matches, rel)
				}
			}
			if len(matches) == 0 {
				return nil, fmt.Errorf("%s matches no files", entry.Pattern)
			}
			sort.Strings(matches)
		} else {
			info, err := os.Stat(filepath.Join(root, filepath.FromSlash(entry.Pattern)))
			if err != nil || !info.Mode().IsRegular() {
				return nil, fmt.Errorf("%s is listed but is not a file in this checkout", entry.Pattern)
			}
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
		content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return nil, err
		}
		if len(content) > MaxDocumentBytes {
			return nil, fmt.Errorf("%s is %d KB; Fulcrum takes at most %d KB per document", rel, len(content)/1024, MaxDocumentBytes/1024)
		}
		if !utf8.Valid(content) {
			return nil, fmt.Errorf("%s is not UTF-8 text", rel)
		}
		files = append(files, File{Path: rel, Title: titles[rel], Content: string(content)})
	}
	return files, nil
}

// globRegexp translates a slash-separated glob: `**/` matches zero or more
// directories, `**` anything, `*` and `?` stay inside one path segment.
func globRegexp(pattern string) *regexp.Regexp {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		switch {
		case strings.HasPrefix(pattern[i:], "**/"):
			b.WriteString("(?:.*/)?")
			i += 2
		case strings.HasPrefix(pattern[i:], "**"):
			b.WriteString(".*")
			i++
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	return regexp.MustCompile(b.String())
}
