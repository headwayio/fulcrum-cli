package mcpserver_test

import (
	"strings"
	"testing"

	"github.com/headwayio/fulcrum-cli/internal/api"
	"github.com/headwayio/fulcrum-cli/internal/mcpserver"
)

func knowledgeCatalogue(names ...string) []api.ToolDefinition {
	tools := catalogue()
	for _, name := range names {
		tools = append(tools, api.ToolDefinition{
			Name: name, Description: name,
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		})
	}
	return tools
}

func TestTheBridgeTellsTheHarnessToUseTheProjectsKnowledge(t *testing.T) {
	deps := &fakeDeps{tools: knowledgeCatalogue("propose_project_note", "search_project_notes", "get_project_note",
		"list_context_documents", "get_context_document", "propose_context_document_change")}

	session := connect(t, deps, t.TempDir())
	instructions := session.InitializeResult().Instructions

	for _, want := range []string{
		"not your local memory",
		"search_project_notes",
		"list_context_documents / get_context_document",
		`states a rule ("always…", "never…")`,
		"a choice between options is made",
		"the cause of a non-obvious failure",
		"Record each decision the person makes about a project at the time it is made",
		`propose_project_note with kind "decision"`,
		"Record decisions and findings, not a transcript",
		"stay in your local memory",
		"propose_context_document_change",
		"Never put secrets, credentials, tokens or personal data in a note or a document proposal.",
		"Anyone on the project can read a proposal before it is accepted.",
	} {
		if !strings.Contains(instructions, want) {
			t.Errorf("instructions missing %q:\n%s", want, instructions)
		}
	}
}

// A proposal is not private until it is accepted: every member who can open
// the project reads it on the review page. The instructions once said the
// opposite, in the same breath as asking for "the cause of a non-obvious
// failure" — which is often a connection string or a token.
func TestInstructionsDoNotCallAProposalPrivate(t *testing.T) {
	every := mcpserver.Instructions(knowledgeCatalogue("propose_project_note", "search_project_notes",
		"list_context_documents", "get_context_document", "propose_context_document_change"))
	for _, wrong := range []string{"before anyone else reads it", "accepts it before anyone"} {
		if strings.Contains(every, wrong) {
			t.Errorf("instructions still promise privacy (%q):\n%s", wrong, every)
		}
	}

	// The warning names only the ways of proposing this server has.
	notesOnly := mcpserver.Instructions(knowledgeCatalogue("propose_project_note", "search_project_notes"))
	if !strings.Contains(notesOnly, "Never put secrets, credentials, tokens or personal data in a note. ") ||
		strings.Contains(notesOnly, "document proposal") || strings.Contains(notesOnly, "list_context_documents") {
		t.Errorf("notes-only instructions:\n%s", notesOnly)
	}
	documentsOnly := mcpserver.Instructions(knowledgeCatalogue("list_context_documents", "get_context_document",
		"propose_context_document_change"))
	if !strings.Contains(documentsOnly, "Never put secrets, credentials, tokens or personal data in a document proposal. ") ||
		strings.Contains(documentsOnly, "in a note") {
		t.Errorf("documents-only instructions:\n%s", documentsOnly)
	}
	// Nothing to propose with, nothing to warn about.
	readOnly := mcpserver.Instructions(knowledgeCatalogue("list_context_documents", "get_context_document"))
	if strings.Contains(readOnly, "Never put secrets") {
		t.Errorf("read-only instructions warn about a proposal nobody can make:\n%s", readOnly)
	}
}

func TestInstructionsNameOnlyToolsTheServerHas(t *testing.T) {
	onlyDocuments := mcpserver.Instructions(knowledgeCatalogue("list_context_documents", "get_context_document"))
	if strings.Contains(onlyDocuments, "propose_project_note") || !strings.Contains(onlyDocuments, "list_context_documents") {
		t.Errorf("documents-only instructions:\n%s", onlyDocuments)
	}
	if strings.Contains(onlyDocuments, "propose_context_document_change") {
		t.Errorf("named a propose tool the catalogue lacks:\n%s", onlyDocuments)
	}

	if got := mcpserver.Instructions(catalogue()); got != "" {
		t.Errorf("a deploy without the knowledge tools should get no instructions, got:\n%s", got)
	}

	session := connect(t, &fakeDeps{tools: catalogue()}, t.TempDir())
	if got := session.InitializeResult().Instructions; got != "" {
		t.Errorf("initialize carried instructions for tools that do not exist: %q", got)
	}
}
