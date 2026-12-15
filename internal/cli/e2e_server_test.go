package cli

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// fixtureServer is a tiny in-memory Fulcrum serving the vendored corpus:
// enough contract to exercise every CLI verb end to end without Rails.
type fixtureServer struct {
	*httptest.Server

	mu        sync.Mutex
	proposals []map[string]any
	drafts    []map[string]any
	nextID    int64
	// Server-side edits to corpus documents, so a script can move a document
	// out from under the workspace and produce a real conflict.
	overrides map[string]string
	revisions int
	multiOrg  bool
	// telemetry is every turn index posted, in arrival order, and
	// telemetryEpisodes the episode each one named (0 when it named none).
	telemetry         []int
	telemetryEpisodes []int
	// failTelemetryPost, when set, refuses that telemetry post (1 is the
	// next one to arrive) once, recording none of its turns.
	failTelemetryPost int
	// The project's context documents (FULC-120): what a pull reads —
	// the files a mirror push put there among them — and the proposals
	// filed against them.
	contextDocs      []map[string]any
	// contextListFails makes the list of a project's documents answer 500,
	// so a script can see what a push or a pull does when it cannot be read.
	contextListFails bool
	contextProposals []map[string]any
}

const fixtureToken = "corpus-token"

func corpusFile(parts ...string) []byte {
	raw, err := os.ReadFile(filepath.Join(append([]string{"..", "..", "corpus"}, parts...)...))
	if err != nil {
		panic(err)
	}
	return raw
}

func newFixtureServer() *fixtureServer {
	f := &fixtureServer{nextID: 101, overrides: map[string]string{}}
	mux := http.NewServeMux()
	f.registerContextDocuments(mux)

	mux.HandleFunc("GET /api/agent_context/skills", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if len(f.drafts) == 0 && len(f.overrides) == 0 {
			w.Write(corpusFile("manifest.json"))
			return
		}
		var manifest map[string]any
		json.Unmarshal(corpusFile("manifest.json"), &manifest)
		docs := manifest["documents"].([]any)
		// Server-side edits move the document's digest, exactly as a real
		// edit would.
		for _, entry := range docs {
			row := entry.(map[string]any)
			if content, edited := f.overrides[row["slug"].(string)]; edited {
				row["digest"] = fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
			}
		}
		// Session drafts append, like the server's creator-only rows.
		for _, d := range f.drafts {
			row := map[string]any{}
			for k, v := range d {
				if k != "content" {
					row[k] = v
				}
			}
			docs = append(docs, row)
		}
		manifest["documents"] = docs
		json.NewEncoder(w).Encode(manifest)
	})

	mux.HandleFunc("POST /api/agent_context/skills", func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Name string `json:"name"`
		}
		json.NewDecoder(r.Body).Decode(&payload)
		f.mu.Lock()
		for _, d := range f.drafts {
			if d["slug"] == "skill-"+payload.Name {
				f.mu.Unlock()
				w.WriteHeader(http.StatusUnprocessableEntity)
				json.NewEncoder(w).Encode(map[string]any{
					"error": fmt.Sprintf("a skill named %q already exists", payload.Name),
					"code":  "skill_exists",
				})
				return
			}
		}
		f.mu.Unlock()
		content := fmt.Sprintf("---\nname: %s\ndescription: One line saying when an agent should reach for this skill.\n---\n\n# %s\n\nTemplate body.\n",
			payload.Name, payload.Name)
		draft := map[string]any{
			"slug": "skill-" + payload.Name, "filename": "skill-" + payload.Name + ".md",
			"format": "markdown", "digest": fmt.Sprintf("draft-digest-%s", payload.Name),
			"version": 1, "proposal_slug": "skill-" + payload.Name,
			"draft": true, "content": content,
		}
		f.mu.Lock()
		f.drafts = append(f.drafts, draft)
		f.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(draft)
	})
	mux.HandleFunc("/api/agent_context/skills/", func(w http.ResponseWriter, r *http.Request) {
		requested := strings.TrimPrefix(r.URL.Path, "/api/agent_context/skills/")
		f.mu.Lock()
		content, edited := f.overrides[requested]
		f.mu.Unlock()
		if edited {
			w.Header().Set("Content-Type", "text/markdown")
			w.Write([]byte(content))
			return
		}

		switch requested {
		case "estimation-rubric":
			w.Header().Set("Content-Type", "text/markdown")
			w.Write(corpusFile("documents", "estimation-rubric.md"))
		case "estimation-rubric-source":
			w.Header().Set("Content-Type", "application/json")
			w.Write(corpusFile("documents", "estimation-rubric.json"))
		case "skill-corpus-writing-specs":
			w.Header().Set("Content-Type", "text/markdown")
			w.Write(corpusFile("documents", "skill-corpus-writing-specs.md"))
		default:
			slug := strings.TrimPrefix(r.URL.Path, "/api/agent_context/skills/")
			f.mu.Lock()
			for _, d := range f.drafts {
				if d["slug"] == slug {
					f.mu.Unlock()
					w.Header().Set("Content-Type", "text/markdown")
					w.Write([]byte(d["content"].(string)))
					return
				}
			}
			f.mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			w.Write(corpusFile("errors", "unknown_document.json"))
		}
	})

	mux.HandleFunc("GET /api/agent_context/proposals", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		rows := make([]map[string]any, len(f.proposals))
		for i := range f.proposals {
			rows[len(f.proposals)-1-i] = f.proposals[i] // newest first
		}
		json.NewEncoder(w).Encode(map[string]any{"proposals": rows})
	})
	mux.HandleFunc("POST /api/agent_context/proposals", func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Slug       string         `json:"slug"`
			Document   map[string]any `json:"document"`
			BaseDigest string         `json:"base_digest"`
			Note       string         `json:"note"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.Document == nil {
			w.WriteHeader(http.StatusUnprocessableEntity)
			json.NewEncoder(w).Encode(map[string]any{"errors": []string{"document is required"}})
			return
		}
		f.mu.Lock()
		id := f.nextID
		f.nextID++
		content, _ := payload.Document["content"].(string)
		f.proposals = append(f.proposals, map[string]any{
			"id": id, "slug": payload.Slug, "status": "pending", "note": payload.Note,
			"proposed_content": content,
			"base_digest":      payload.BaseDigest, "based_on_current": true,
			"created_at": "2026-07-01T12:00:00Z", "resolved_at": nil,
			"resolved_by_name": nil, "changed_sections": []string{"components"},
		})
		f.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{
			"id": id, "status": "pending", "based_on_current": true,
			"review_url": fmt.Sprintf("/knowledge_proposals/%d", id),
		})
	})

	mux.HandleFunc("GET /api/agent_context/projects", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"projects": []map[string]any{
			{"id": 1, "name": "Acme App", "client_name": "Acme",
				"has_architecture_profile": false, "architecture_collected_at": nil},
			{"id": 2, "name": "Fulcrum Dogfood", "client_name": "Headway",
				"has_architecture_profile": true, "architecture_collected_at": "2026-07-01T12:00:00Z"},
			{"id": 3, "name": "Fulcrum Website", "client_name": "Headway",
				"has_architecture_profile": false, "architecture_collected_at": nil},
		}})
	})

	mux.HandleFunc("GET /api/agent_context/projects/{id}/context_without_estimates", func(w http.ResponseWriter, r *http.Request) {
		contextBundle(w, r, "---\nname: project-context\nestimates: withheld\n---\n\n## Estimation Rubric\n\n| Mapping engine | withheld |\n")
	})

	mux.HandleFunc("GET /api/agent_context/projects/{id}/context", func(w http.ResponseWriter, r *http.Request) {
		contextBundle(w, r, "---\nname: project-context\n---\n\n## Estimation Rubric\n\nEstimate each feature per role.\n")
	})

	mux.HandleFunc("POST /api/agent_context/projects/{id}/features", func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		var payload struct {
			ActionName string           `json:"action_name"`
			Features   []map[string]any `json:"features"`
		}
		json.NewDecoder(r.Body).Decode(&payload)
		if id < 1 || id > 3 {
			w.WriteHeader(http.StatusUnprocessableEntity)
			w.Write(corpusFile("errors", "unknown_project.json"))
			return
		}
		if payload.ActionName != "add" {
			w.WriteHeader(http.StatusUnprocessableEntity)
			json.NewEncoder(w).Encode(map[string]any{
				"error": "only the add action can be pushed", "code": "unsupported_action",
			})
			return
		}
		created := make([]map[string]any, 0, len(payload.Features))
		for _, feature := range payload.Features {
			created = append(created, map[string]any{
				"id": 42, "ai_feature_id": feature["id"], "name": feature["name"],
				"moscow_priority": feature["moscow_priority"], "release": nil,
				// 18.67 snapped to M, as the server derives it.
				"estimates": []map[string]any{
					{"role": "Development", "complexity": "M", "hours": 16.0},
				},
			})
		}
		// The fixture token has direct access on project 2 only, so a push
		// there goes onto the board and a push anywhere else waits.
		status := "pending_review"
		if id == 2 {
			status = "accepted"
		}
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{
			"project_id": id, "status": status,
			"created": created, "skipped": []any{}, "dropped": []any{},
			"review_url": "https://fulcrum.test/projects/" + r.PathValue("id"),
		})
	})

	// The hosted MCP endpoint, for the tools the feature commands call
	// directly. One JSON-RPC request in, one out; a tool that refuses answers
	// 200 with isError set, as the server does.
	mux.HandleFunc("POST /mcp", func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		json.NewDecoder(r.Body).Decode(&request)
		text, isError := fixtureTool(request.Params.Name, request.Params.Arguments)
		json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0", "id": request.ID,
			"result": map[string]any{
				"content": []map[string]any{{"type": "text", "text": text}},
				"isError": isError,
			},
		})
	})

	mux.HandleFunc("POST /api/agent_context/architecture", func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			ProjectID int64          `json:"project_id"`
			Facts     map[string]any `json:"facts"`
		}
		json.NewDecoder(r.Body).Decode(&payload)
		if payload.ProjectID < 1 || payload.ProjectID > 3 {
			w.WriteHeader(http.StatusUnprocessableEntity)
			w.Write(corpusFile("errors", "unknown_project.json"))
			return
		}
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{
			"project_id": payload.ProjectID, "source": "local_scan",
			"collected_at": "2026-07-01T12:00:00Z",
		})
	})

	// Telemetry records which turns arrived, in order, and answers with the
	// corpus receipt; the hook only needs to know the post landed.
	mux.HandleFunc("POST /api/agent_context/telemetry", func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Turns []struct {
				TurnIndex int `json:"turn_index"`
				Episode   int `json:"episode"`
			} `json:"turns"`
		}
		json.NewDecoder(r.Body).Decode(&payload)
		f.mu.Lock()
		if f.failTelemetryPost > 0 {
			f.failTelemetryPost--
			if f.failTelemetryPost == 0 {
				f.mu.Unlock()
				w.WriteHeader(http.StatusServiceUnavailable)
				w.Write([]byte(`{"error":"unavailable","code":"unavailable"}`))
				return
			}
		}
		for _, turn := range payload.Turns {
			f.telemetry = append(f.telemetry, turn.TurnIndex)
			f.telemetryEpisodes = append(f.telemetryEpisodes, turn.Episode)
		}
		f.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		w.Write(corpusFile("telemetry", "receipt.json"))
	})

	authed := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		ambiguous := f.multiOrg
		f.mu.Unlock()
		if ambiguous {
			// What the server sends a token that reaches several orgs.
			w.WriteHeader(http.StatusUnprocessableEntity)
			json.NewEncoder(w).Encode(map[string]any{
				"error": "organization required: pass organization_id",
				"code":  "organization_required",
				"organizations": []map[string]any{
					{"id": 2, "name": "Headway"}, {"id": 21, "name": "Jono"},
				},
			})
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+fixtureToken {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write(corpusFile("errors", "unauthorized.json"))
			return
		}
		mux.ServeHTTP(w, r)
	})

	f.Server = httptest.NewServer(authed)
	return f
}

// fixtureTool answers the MCP tools the feature commands call, echoing the
// arguments it was given so a script can assert what the CLI sent.
func fixtureTool(name string, arguments map[string]any) (string, bool) {
	card, _ := arguments["feature"].(string)
	if card == "NOPE-1" {
		return `No card matching "NOPE-1" in Acme. Short ids look like FUL-17; use find_features to locate it.`, true
	}
	switch name {
	case "get_feature":
		return "# " + card + " — Mapping engine\n\n## Waiting for review\n\n" +
			"None of this is part of the card yet — it takes effect only if it is accepted.\n\n" +
			"**1 PRD suggestion** — call get_prd_suggestions to read it in full:\n\n" +
			"- add to the requirements: First draft (sug-aaa111)", false
	case "get_feature_prd":
		if arguments["pending"] == true {
			return "# Proposed product requirements — " + card + " Mapping engine\n\n" +
				"Waiting for review: this is NOT on the card yet.\n\nMaps and validates fields.", false
		}
		return "# Product requirements — " + card + " Mapping engine\n\nMaps imported fields.", false
	case "get_prd_suggestions":
		if id, ok := arguments["suggestion"].(string); ok {
			return "### " + id + " — pending (PRD chat) — add to the requirements\n\nWould add:\n\nThe whole draft.", false
		}
		return card + " requirement suggestions:\n\n### sug-aaa111 — pending (PRD chat) — add to the requirements\n\n" +
			"Would add:\n\n## Overview", false
	case "review_pending":
		if card == "" {
			project, _ := arguments["project"].(string)
			return "Waiting for review on " + project + ":\n\nProposals in the Inbox (get_feature reads one):\n" +
				"- **feature 42** Rewrite importer — pushed by dana", false
		}
		decision, _ := arguments["decision"].(string)
		reason, _ := arguments["reason"].(string)
		if card == "LOCKED-1" {
			return "LOCKED-1 is locked. Accepting onto a locked card means unlocking it, which a person does in Fulcrum.", true
		}
		if suggestion, ok := arguments["suggestion"].(string); ok {
			return decision + "ed the PRD suggestion " + suggestion + " on " + card + " (reason: " + reason + ")", false
		}
		return decision + "ed the proposal " + card + " (reason: " + reason + ")", false
	}
	return "unknown tool " + name, true
}

// resolveProposalStatus is the `srv apply|reject <id>` control surface.
func (f *fixtureServer) resolveProposalStatus(id int64, status string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.proposals {
		if p["id"] != id {
			continue
		}
		p["status"] = status
		p["resolved_at"] = "2026-07-01T13:00:00Z"
		p["resolved_by_name"] = "Ada Admin"
		p["changed_sections"] = nil

		// Applying a proposal for a draft publishes it, exactly as the server
		// does: the content becomes the new version and the draft flag clears,
		// so everyone sees it from here on.
		if status == "applied" {
			for _, d := range f.drafts {
				if d["slug"] != p["slug"] {
					continue
				}
				if content, ok := p["proposed_content"].(string); ok && content != "" {
					d["content"] = content
					d["digest"] = fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
				}
				d["draft"] = false
				d["version"] = 2
			}
		}
		return true
	}
	return false
}

func (f *fixtureServer) proposalCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.proposals)
}

// editDocument rewrites a corpus document server-side: the manifest digest
// moves and the body changes, which is what a real edit in Fulcrum looks
// like to a client that already synced.
func (f *fixtureServer) editDocument(slug, replace, with string) bool {
	base := map[string]string{
		"skill-corpus-writing-specs": "documents/skill-corpus-writing-specs.md",
		"estimation-rubric":          "documents/estimation-rubric.md",
	}[slug]
	if base == "" {
		return false
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	current, edited := f.overrides[slug]
	if !edited {
		current = string(corpusFile(filepath.FromSlash(base)))
	}
	if !strings.Contains(current, replace) {
		return false
	}
	f.overrides[slug] = strings.Replace(current, replace, with, 1)
	f.revisions++
	return true
}

func parseID(s string) int64 {
	id, _ := strconv.ParseInt(s, 10, 64)
	return id
}

// contextBundle answers both context endpoints alike; only the body differs,
// as it does on the server.
func contextBundle(w http.ResponseWriter, r *http.Request, body string) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if id < 1 || id > 3 {
		w.WriteHeader(http.StatusUnprocessableEntity)
		w.Write(corpusFile("errors", "unknown_project.json"))
		return
	}
	// A gapped scale, so a midpoint case is present and the client's
	// round-up rule is actually exercised by `fulcrum context`.
	scale := []map[string]any{
		{"label": "S", "points": 1, "hours": 4.0},
		{"label": "M", "points": 3, "hours": 16.0},
		{"label": "L", "points": 5, "hours": 40.0},
	}
	json.NewEncoder(w).Encode(map[string]any{
		"project":  map[string]any{"id": id, "name": "Acme App"},
		"digest":   "abc123def4567890abc123def4567890abc123def4567890abc123def4567890",
		"filename": fmt.Sprintf("project-%d-context.md", id),
		"format":   "markdown",
		"body":     body,
		"snapping_fixtures": map[string]any{
			"scale":            scale,
			"expected_formula": "(low + 4 * likely + high) / 6",
			"rule":             "Nearest label by hours; an exact midpoint rounds UP.",
			"cases": []map[string]any{
				{"hours": 4.0, "label": "S"},
				{"hours": 10.0, "label": "M"},
				{"hours": 16.0, "label": "M"},
				{"hours": 28.0, "label": "L"},
				{"hours": 40.0, "label": "L"},
			},
		},
	})
}
