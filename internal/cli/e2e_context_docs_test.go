package cli

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/rogpeppe/go-internal/testscript"
)

func digestOf(content string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(content))) }

var notSlug = regexp.MustCompile(`[^a-z0-9_-]+`)

// repoDocument is a mirrored file as the server lists it: source "repo", the
// path it came from, and the repository that pushed it.
func repoDocument(repository, commit, path, title, content string) map[string]any {
	if title == "" {
		title = path
		for _, line := range strings.Split(content, "\n") {
			if strings.HasPrefix(line, "# ") {
				title = strings.TrimSpace(strings.TrimPrefix(line, "# "))
				break
			}
		}
	}
	return map[string]any{
		"slug": "repo-" + strings.Trim(notSlug.ReplaceAllString(strings.ToLower(path), "-"), "-"), "title": title,
		"source": "repo", "path": path, "repository": repository, "commit": commit,
		"version": 1, "digest": digestOf(content), "updated_at": "2026-11-24T12:00:00Z", "content": content,
	}
}

// registerContextDocuments serves the three context-document endpoints the
// way crows-nest #367 does: a pull lists active documents with content, a
// mirror push replaces the repo-sourced set, a proposal is filed and never
// written.
//
// Mirrored files are kept among the documents, as the server keeps them, so
// a push can be asked what it is about to replace. Like the server, the
// mirrored set is the project's: a push from a repository other than the one
// already mirrored is refused unless it sends replace_other_repositories,
// and then it replaces EVERY repo-sourced document.
func (f *fixtureServer) registerContextDocuments(mux *http.ServeMux) {
	deploys := "# Deploys\n\nPush to main; Render ships it.\n"
	digest := "## Where things stand\n\nBuilding invoices.\n"
	f.contextDocs = []map[string]any{
		{"slug": "deploys", "title": "Deploys", "source": "fulcrum", "path": nil, "repository": nil, "commit": nil,
			"version": 2, "digest": digestOf(deploys), "updated_at": "2026-11-24T12:00:00Z", "content": deploys},
		{"slug": "project-digest", "title": "Project digest", "source": "generated", "path": nil, "repository": nil,
			"commit": nil, "version": 1, "digest": digestOf(digest), "updated_at": "2026-11-24T12:00:00Z", "content": digest},
	}

	known := func(w http.ResponseWriter, r *http.Request) (int64, bool) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if id < 1 || id > 3 {
			w.WriteHeader(http.StatusUnprocessableEntity)
			w.Write(corpusFile("errors", "unknown_project.json"))
			return 0, false
		}
		return id, true
	}

	mux.HandleFunc("GET /api/agent_context/projects/{id}/context_documents", func(w http.ResponseWriter, r *http.Request) {
		id, ok := known(w, r)
		if !ok {
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.contextListFails {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]any{"error": "something went wrong", "code": "server_error"})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{
			"project": map[string]any{"id": id, "name": "Acme App"}, "documents": f.contextDocs,
		})
	})

	mux.HandleFunc("POST /api/agent_context/projects/{id}/context_documents/mirror", func(w http.ResponseWriter, r *http.Request) {
		id, ok := known(w, r)
		if !ok {
			return
		}
		var payload struct {
			Repository string `json:"repository"`
			Commit     string `json:"commit"`
			Replace    bool   `json:"replace_other_repositories"`
			Documents  []struct {
				Path, Title, Content string
			} `json:"documents"`
		}
		json.NewDecoder(r.Body).Decode(&payload)
		refuse := func(reason string) {
			w.WriteHeader(http.StatusUnprocessableEntity)
			json.NewEncoder(w).Encode(map[string]any{"error": reason, "code": "refused"})
		}
		if len(payload.Documents) == 0 {
			refuse("a push needs at least one document")
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if !payload.Replace {
			for _, doc := range f.contextDocs {
				if doc["source"] == "repo" && !strings.EqualFold(fmt.Sprint(doc["repository"]), payload.Repository) {
					refuse(fmt.Sprintf("this project already mirrors documents from %v. A push replaces every mirrored "+
						"document on the project, so one from %s would archive or overwrite them.", doc["repository"], payload.Repository))
					return
				}
			}
		}
		counts := map[string]int{}
		existing := map[string]map[string]any{}
		var kept []map[string]any
		for _, doc := range f.contextDocs {
			if doc["source"] == "repo" {
				existing[doc["path"].(string)] = doc
			} else {
				kept = append(kept, doc)
			}
		}
		for _, pushed := range payload.Documents {
			next := repoDocument(payload.Repository, payload.Commit, pushed.Path, pushed.Title, pushed.Content)
			previous, existed := existing[pushed.Path]
			switch {
			case !existed:
				counts["created"]++
			case previous["content"] == pushed.Content:
				counts["unchanged"]++
				next["version"] = previous["version"]
			default:
				counts["updated"]++
				next["version"] = previous["version"].(int) + 1
			}
			delete(existing, pushed.Path)
			kept = append(kept, next)
		}
		counts["archived"] = len(existing)
		f.contextDocs = kept
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{
			"project_id": id, "created": counts["created"], "updated": counts["updated"],
			"unchanged": counts["unchanged"], "archived": counts["archived"],
		})
	})

	mux.HandleFunc("POST /api/agent_context/projects/{id}/context_documents/proposals", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := known(w, r); !ok {
			return
		}
		var payload map[string]any
		json.NewDecoder(r.Body).Decode(&payload)
		f.mu.Lock()
		defer f.mu.Unlock()
		reference, _ := payload["document"].(string)
		var target map[string]any
		for _, doc := range f.contextDocs {
			if doc["slug"] == reference || strings.EqualFold(fmt.Sprint(doc["title"]), reference) {
				target = doc
			}
		}
		if target != nil && target["source"] == "generated" {
			w.WriteHeader(http.StatusUnprocessableEntity)
			json.NewEncoder(w).Encode(map[string]any{"error": "generated by Fulcrum", "code": "refused"})
			return
		}
		f.nextID++
		payload["id"] = f.nextID
		f.contextProposals = append(f.contextProposals, payload)
		title, stale := reference, false
		if target != nil {
			title = target["title"].(string)
			base, _ := payload["base_digest"].(string)
			stale = base != target["digest"]
		}
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{
			"id": f.nextID, "status": "pending", "document": title, "new_document": target == nil, "stale": stale,
		})
	})
}

// contextSrv is the scripts' control surface for context documents:
//
//	srv docs-edit <slug> <new content>      the document moves on server-side
//	srv docs-archive <slug>                 the document leaves Fulcrum
//	srv docs-write <slug> <title> <content> somebody writes a document in Fulcrum
//	srv docs-seed-repo <repo> <path> <content>  a repository already mirrors this file
//	srv docs-proposals <n>                  exactly n proposals were filed
//	srv docs-proposal <n> <key> <value>     proposal n (1-based) sent key=value
//	srv docs-mirrored [path ...]            the mirrored set is exactly these paths
//	srv docs-mirrored-from <repo> [path ...]  …and every one came from this repository
//	srv docs-list-fails on|off              the list of documents answers 500
func (f *fixtureServer) contextSrv(ts *testscript.TestScript, args []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	text := func(words []string) string { return strings.ReplaceAll(strings.Join(words, " "), `\n`, "\n") }
	switch args[0] {
	case "docs-write":
		if len(args) < 4 {
			ts.Fatalf("usage: srv docs-write <slug> <title> <content>")
		}
		content := text(args[3:])
		f.contextDocs = append(f.contextDocs, map[string]any{
			"slug": args[1], "title": args[2], "source": "fulcrum", "path": nil, "repository": nil, "commit": nil,
			"version": 1, "digest": digestOf(content), "updated_at": "2026-11-24T12:00:00Z", "content": content,
		})
	case "docs-seed-repo":
		if len(args) < 4 {
			ts.Fatalf("usage: srv docs-seed-repo <repository> <path> <content>")
		}
		f.contextDocs = append(f.contextDocs, repoDocument(args[1], "abc1234", args[2], "", text(args[3:])))
	case "docs-edit":
		for _, doc := range f.contextDocs {
			if doc["slug"] == args[1] {
				content := strings.ReplaceAll(strings.Join(args[2:], " "), `\n`, "\n")
				doc["content"] = content
				doc["digest"] = digestOf(content)
				doc["version"] = doc["version"].(int) + 1
				return
			}
		}
		ts.Fatalf("no context document %q", args[1])
	case "docs-archive":
		kept := f.contextDocs[:0]
		for _, doc := range f.contextDocs {
			if doc["slug"] != args[1] {
				kept = append(kept, doc)
			}
		}
		f.contextDocs = kept
	case "docs-list-fails":
		if len(args) != 2 || (args[1] != "on" && args[1] != "off") {
			ts.Fatalf("usage: srv docs-list-fails on|off")
		}
		f.contextListFails = args[1] == "on"
	case "docs-proposals":
		want, err := strconv.Atoi(args[1])
		ts.Check(err)
		if len(f.contextProposals) != want {
			ts.Fatalf("server has %d context proposal(s), want %d", len(f.contextProposals), want)
		}
	case "docs-proposal":
		n, err := strconv.Atoi(args[1])
		ts.Check(err)
		if n < 1 || n > len(f.contextProposals) {
			ts.Fatalf("no context proposal %d", n)
		}
		got := fmt.Sprint(f.contextProposals[n-1][args[2]])
		want := strings.ReplaceAll(strings.Join(args[3:], " "), `\n`, "\n")
		if got != want {
			ts.Fatalf("proposal %d %s = %q, want %q", n, args[2], got, want)
		}
	case "docs-mirrored", "docs-mirrored-from":
		want := append([]string{}, args[1:]...)
		repository := ""
		if args[0] == "docs-mirrored-from" {
			repository, want = args[1], append([]string{}, args[2:]...)
		}
		var paths []string
		for _, doc := range f.contextDocs {
			if doc["source"] != "repo" {
				continue
			}
			paths = append(paths, doc["path"].(string))
			if repository != "" && doc["repository"] != repository {
				ts.Fatalf("%s was mirrored from %v, want %s", doc["path"], doc["repository"], repository)
			}
		}
		sort.Strings(paths)
		sort.Strings(want)
		if strings.Join(paths, " ") != strings.Join(want, " ") {
			ts.Fatalf("mirrored %v, want %v", paths, want)
		}
	}
}
