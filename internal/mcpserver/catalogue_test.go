package mcpserver_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/headwayio/fulcrum-cli/internal/api"
)

// The bridge restates no tool, so nothing in this binary changes when the
// server adds one. Every re-vendor of corpus/ rests on that claim. These
// tests run the vendored catalogue itself through the bridge, so the claim is
// checked against whatever tools the corpus holds each time it is copied
// over, rather than against the two stand-ins in catalogue().

// vendoredCatalogue is the server's own tools/list response, as corpus/ pins
// it.
func vendoredCatalogue(t *testing.T) []api.ToolDefinition {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "corpus", "mcp-rpc", "tools-list.json"))
	if err != nil {
		t.Fatalf("read the vendored catalogue: %v", err)
	}
	var envelope struct {
		Result struct {
			Tools []api.ToolDefinition `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("decode the vendored catalogue: %v", err)
	}
	if len(envelope.Result.Tools) == 0 {
		t.Fatal("the vendored catalogue holds no tools")
	}
	return envelope.Result.Tools
}

func asJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(raw)
}

// A harness sees each tool exactly as the server wrote it: its name, its
// description and its schema, and one tool of the bridge's own.
func TestEveryVendoredToolIsServedAsTheServerWroteIt(t *testing.T) {
	served := vendoredCatalogue(t)
	session := connect(t, &fakeDeps{tools: served}, t.TempDir())

	listed := map[string]*mcp.Tool{}
	for tool, err := range session.Tools(context.Background(), nil) {
		if err != nil {
			t.Fatalf("list tools: %v", err)
		}
		listed[tool.Name] = tool
	}

	if _, ok := listed["where_am_i"]; !ok {
		t.Error("where_am_i is missing beside the server's tools")
	}
	if len(listed) != len(served)+1 {
		t.Errorf("listed %d tools, want the %d vendored plus where_am_i", len(listed), len(served))
	}

	for _, want := range served {
		got, ok := listed[want.Name]
		if !ok {
			t.Errorf("%s is in the vendored catalogue and is not served", want.Name)
			continue
		}
		if got.Description != want.Description {
			t.Errorf("%s: the description changed on the way through", want.Name)
		}
		if asJSON(t, got.InputSchema) != asJSON(t, want.InputSchema) {
			t.Errorf("%s: the schema changed on the way through\n got: %s\nwant: %s",
				want.Name, asJSON(t, got.InputSchema), asJSON(t, want.InputSchema))
		}
	}
}

// Every tool is forwarded under its own name. In a linked checkout, a tool
// whose schema requires a project is handed the checkout's, and no other tool
// is.
func TestEveryVendoredToolIsForwardedWithTheCheckoutsProjectOnlyWhenRequired(t *testing.T) {
	served := vendoredCatalogue(t)
	deps := &fakeDeps{tools: served}
	session := connect(t, deps, linkedCheckout(t))

	for _, tool := range served {
		before := len(deps.calls)
		if _, isError := callText(t, session, tool.Name, map[string]any{}); isError {
			t.Errorf("%s: the forwarded call came back as a failure", tool.Name)
			continue
		}
		if len(deps.calls) != before+1 {
			t.Errorf("%s: forwarded %d calls, want 1", tool.Name, len(deps.calls)-before)
			continue
		}

		call := deps.calls[before]
		if call.name != tool.Name {
			t.Errorf("%s was forwarded as %s", tool.Name, call.name)
		}

		project, filled := call.arguments["project"]
		switch required := requiresProject(tool); {
		case required && project != "24":
			t.Errorf("%s requires a project and was forwarded with %v, want the checkout's 24", tool.Name, project)
		case !required && filled:
			t.Errorf("%s does not require a project and was forwarded with %v", tool.Name, project)
		}
	}
}

// requiresProject reads the schema as the server wrote it, independently of
// the bridge's own reading.
func requiresProject(tool api.ToolDefinition) bool {
	required, _ := tool.InputSchema["required"].([]any)
	for _, name := range required {
		if name == "project" {
			return true
		}
	}
	return false
}
