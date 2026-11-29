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
		"stay in your local memory",
		"propose_context_document_change",
	} {
		if !strings.Contains(instructions, want) {
			t.Errorf("instructions missing %q:\n%s", want, instructions)
		}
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
