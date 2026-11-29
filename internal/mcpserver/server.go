// Package mcpserver is the client's third face: a Model Context Protocol
// server that lets a coding harness — Claude Code, Codex, Kimi Code — pull
// Fulcrum context mid-session, rather than being handed one snapshot at
// launch and going stale from there.
//
// It is a BRIDGE, not a second implementation. The tool catalogue is fetched
// from the server and forwarded back to it, so a tool added in Rails reaches
// every developer on the next call rather than the next release of this
// binary. Nothing here restates a tool's name, description or schema.
//
// What it DOES add is the half a hosted server structurally cannot: this
// process runs inside the developer's checkout, so it can answer "which
// project is this" from the .fulcrum directory rather than making the model
// ask.
//
// Like internal/cli it sits over the kernel packages and never imports the
// TUI. Unlike internal/cli it must NEVER write to stdout: under the stdio
// transport that pipe is the JSON-RPC channel itself, and a single stray
// write corrupts the session for the rest of its life. Diagnostics go to
// stderr, which every harness captures as server logs.
package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/headwayio/fulcrum-cli/internal/agenthook"
	"github.com/headwayio/fulcrum-cli/internal/api"
	"github.com/headwayio/fulcrum-cli/internal/projectctx"
)

// Deps is the kernel surface the bridge reaches through. An interface rather
// than a *api.Client so the tools are testable without a server, matching the
// seam internal/tui already uses.
type Deps interface {
	McpTools(ctx context.Context) ([]api.ToolDefinition, error)
	McpCall(ctx context.Context, name string, arguments map[string]any) (*api.ToolResult, error)
}

// Server carries what the tools need beyond the protocol itself.
type Server struct {
	deps  Deps
	local *projectctx.Local
	// pinDir is the user's config dir, where a session pin is written when
	// start_work passes through with a session_ref. Empty disables that.
	pinDir string
	// pinMu serializes the pin writes. The SDK handles tool calls
	// concurrently, and finish_work's read-modify-write of a pin must not
	// interleave with a start_work writing the same session's pin.
	pinMu sync.Mutex
}

// New fetches the catalogue and builds a server exposing it, plus the local
// tools that only a process in the checkout can answer.
//
// The catalogue is fetched ONCE, at startup, because MCP clients read
// tools/list when they connect and a harness session is short-lived relative
// to a deploy. A tool added server-side reaches an already-running session on
// its next restart, which is the same cadence as any other config change.
func New(ctx context.Context, version string, deps Deps, workingDir, pinDir string) (*mcp.Server, error) {
	definitions, err := deps.McpTools(ctx)
	if err != nil {
		return nil, err
	}

	// A checkout with no .fulcrum is an ordinary state, not a failure: the
	// remote tools all still work, they just have to be told the project.
	local, _ := projectctx.Resolve(workingDir)

	server := mcp.NewServer(&mcp.Implementation{Name: "fulcrum", Version: version},
		&mcp.ServerOptions{Instructions: Instructions(definitions)})
	bridge := &Server{deps: deps, local: local, pinDir: pinDir}

	for _, definition := range definitions {
		bridge.addRemote(server, definition)
	}
	bridge.addWhereAmI(server, workingDir)

	return server, nil
}

// addRemote exposes one server-defined tool, forwarding every call.
func (s *Server) addRemote(server *mcp.Server, definition api.ToolDefinition) {
	tool := &mcp.Tool{
		Name:        definition.Name,
		Description: definition.Description,
		InputSchema: schemaFor(definition),
	}

	needsProject := requiresProject(definition)

	server.AddTool(tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		arguments := decodeArguments(req)

		// Rescue a call that would otherwise hard-fail for want of something
		// this process already knows. Deliberately ONLY when the tool
		// requires a project: filling in an OPTIONAL project would silently
		// narrow a search the caller left open on purpose — "has anyone built
		// this before" is a question about the organization, not this repo.
		if needsProject && s.local != nil && !hasArgument(arguments, "project") {
			arguments["project"] = strconv.FormatInt(s.local.ProjectID, 10)
		}

		// Taken before the call is forwarded: the window opens when the
		// session asked for the episode, which is within the turn that asked.
		calledAt := time.Now().UTC()
		result, err := s.deps.McpCall(ctx, definition.Name, arguments)
		if err != nil {
			return failure("%s", describeCallError(definition.Name, err)), nil
		}
		if !result.IsError {
			switch definition.Name {
			case "start_work":
				s.pinSession(ctx, arguments, result.Text(), calledAt)
			case "finish_work":
				s.finishSession(arguments)
			}
		}
		return &mcp.CallToolResult{
			IsError: result.IsError,
			Content: []mcp.Content{&mcp.TextContent{Text: result.Text()}},
		}, nil
	})
}

// episodeRole lifts the role the server settled on out of start_work's reply
// ("Started episode 3 on feature 1994 as Development. …"), so a session that
// let the role default still posts its turns under the right one.
var episodeRole = regexp.MustCompile(`\bas ([^.\n]+)\.`)

// episodeNumber lifts the number of the episode start_work opened out of the
// same reply, so the session's turns name that episode even when they post
// after its finish_work, and after another episode has opened on the card.
var episodeNumber = regexp.MustCompile(`\bStarted episode (\d+)\b`)

// pinSession records which card a harness session is working, keyed by the
// session_ref the session passed to start_work — the same reference the
// telemetry hook sees as the transcript's session id. Without a session_ref
// there is nothing to key on and the checkout pin stays the answer. The pin
// opens a fresh window at startedAt, replacing whatever the session pinned
// before.
//
// The card's numeric ids come from its brief, exactly as `fulcrum work`
// takes them, because the hook that reads the pin fires on its own and has no
// way to turn a short id into a row. So does the short id the pin names the
// card by: start_work accepts "1994" and "FUL-17" alike, and so does
// finish_work, so the pin keeps the canonical short id beside the numeric one
// and a finish in either form closes it. Every failure is a stderr diagnostic
// and nothing else: start_work already succeeded, and a pin is a courtesy to
// the telemetry, not a condition of the call.
func (s *Server) pinSession(ctx context.Context, arguments map[string]any, reply string, startedAt time.Time) {
	sessionRef := stringArgument(arguments, "session_ref")
	feature := stringArgument(arguments, "feature")
	if s.pinDir == "" || sessionRef == "" || feature == "" {
		return
	}

	brief, err := s.deps.McpCall(ctx, "get_feature", map[string]any{"feature": feature})
	if err != nil || brief.IsError {
		fmt.Fprintf(os.Stderr, "fulcrum: start_work succeeded but the session could not be pinned to %s: %s\n",
			feature, describeBriefFailure(brief, err))
		return
	}
	pin := agenthook.SessionPin{
		Feature:   projectctx.BriefField(brief.Text(), "feature"),
		FeatureID: projectctx.BriefID(brief.Text(), "feature_id"),
		ProjectID: projectctx.BriefID(brief.Text(), "project_id"),
		Role:      stringArgument(arguments, "role"),
		StartedAt: startedAt,
		UpdatedAt: time.Now().UTC(),
	}
	if pin.Feature == "" {
		pin.Feature = feature
	}
	if pin.Role == "" {
		if match := episodeRole.FindStringSubmatch(reply); match != nil {
			pin.Role = strings.TrimSpace(match[1])
		}
	}
	if match := episodeNumber.FindStringSubmatch(reply); match != nil {
		pin.Episode, _ = strconv.Atoi(match[1])
	}
	if pin.FeatureID == 0 || pin.ProjectID == 0 {
		fmt.Fprintf(os.Stderr, "fulcrum: start_work succeeded but %s's brief carries no ids, so the session was not pinned\n", feature)
		return
	}
	s.pinMu.Lock()
	defer s.pinMu.Unlock()
	if err := agenthook.WriteSessionPin(s.pinDir, sessionRef, pin); err != nil {
		fmt.Fprintf(os.Stderr, "fulcrum: could not pin session %s to %s: %v\n", sessionRef, feature, err)
	}
}

// finishSession closes the window of the session's pin when finish_work names
// the card the pin is for, so the session's later turns stop landing on it.
// The finishing turn itself still posts: it started before the window closed.
// Like pinSession, a failure is a diagnostic and nothing more.
func (s *Server) finishSession(arguments map[string]any) {
	sessionRef := stringArgument(arguments, "session_ref")
	feature := stringArgument(arguments, "feature")
	if s.pinDir == "" || sessionRef == "" || feature == "" {
		return
	}
	s.pinMu.Lock()
	defer s.pinMu.Unlock()
	if _, err := agenthook.FinishSessionPin(s.pinDir, sessionRef, feature, time.Now()); err != nil {
		fmt.Fprintf(os.Stderr, "fulcrum: finish_work succeeded but session %s's pin could not be closed: %v\n", sessionRef, err)
	}
}

func describeBriefFailure(brief *api.ToolResult, err error) string {
	if err != nil {
		return err.Error()
	}
	return brief.Text()
}

func stringArgument(arguments map[string]any, key string) string {
	value, _ := arguments[key].(string)
	return strings.TrimSpace(value)
}

// addWhereAmI is the one tool implemented locally, because it is the one
// question a hosted server cannot answer: the model can see the repository,
// but not which Fulcrum project it corresponds to.
func (s *Server) addWhereAmI(server *mcp.Server, workingDir string) {
	tool := &mcp.Tool{
		Name: "where_am_i",
		Description: "Report which Fulcrum project this checkout belongs to. Call it first " +
			"when you are working in a repository and need to act on the board, so you " +
			"do not have to guess the project or ask the user for it. If this checkout " +
			"has no Fulcrum context yet it says so, and the other tools will need a " +
			"project named explicitly.",
		InputSchema: emptySchema(),
	}

	server.AddTool(tool, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if s.local == nil {
			return text(fmt.Sprintf(
				"This checkout (%s) has no Fulcrum project context. Run `fulcrum context "+
					"--project <name>` in it to link one, or name the project explicitly when "+
					"calling the other tools.", workingDir)), nil
		}

		var b strings.Builder
		fmt.Fprintf(&b, "This checkout is Fulcrum project **%s** (id %d).\n\n",
			s.local.ProjectName, s.local.ProjectID)
		fmt.Fprintf(&b, "- Checkout root: %s\n", s.local.Root)
		if s.local.Digest != "" {
			fmt.Fprintf(&b, "- Local estimation context digest: %.12s…\n", s.local.Digest)
		}

		// The pin, when `fulcrum work` set one. Saying which card this
		// checkout is about is the difference between the model guessing and
		// the model knowing.
		if work := projectctx.ReadCurrentWork(s.local.Root); work != nil {
			fmt.Fprintf(&b, "\nCurrently working **%s**", work.Feature)
			if work.Name != "" {
				fmt.Fprintf(&b, " — %s", work.Name)
			}
			if work.Role != "" {
				fmt.Fprintf(&b, " (as %s)", work.Role)
			}
			b.WriteString(".\nCall get_feature on it if you have not read the brief yet.")
		}

		b.WriteString("\n\nTools that need a project use this one unless you name another.")
		return text(b.String()), nil
	})
}

// schemaFor hands the server's schema through untouched, falling back to a
// permissive object when a tool declares none.
func schemaFor(definition api.ToolDefinition) map[string]any {
	if len(definition.InputSchema) == 0 {
		return emptySchema()
	}
	return definition.InputSchema
}

func emptySchema() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{}}
}

func requiresProject(definition api.ToolDefinition) bool {
	required, ok := definition.InputSchema["required"].([]any)
	if !ok {
		return false
	}
	for _, name := range required {
		if value, isString := name.(string); isString && value == "project" {
			return true
		}
	}
	return false
}

// Arguments arrive as raw JSON because Server.AddTool does no validation of
// its own — the schema came from the server and the server revalidates, so
// there is nothing here worth a second opinion.
func decodeArguments(req *mcp.CallToolRequest) map[string]any {
	arguments := map[string]any{}
	if req == nil || req.Params == nil || len(req.Params.Arguments) == 0 {
		return arguments
	}
	_ = json.Unmarshal(req.Params.Arguments, &arguments)
	return arguments
}

func hasArgument(arguments map[string]any, key string) bool {
	value, present := arguments[key]
	if !present || value == nil {
		return false
	}
	text, isString := value.(string)
	return !isString || strings.TrimSpace(text) != ""
}

// describeCallError turns a transport or contract failure into something the
// model can act on. An expired token and an unreachable server call for
// different next moves, and "call failed" tells it neither.
//
// A missing scope or organization never reaches here: POST /mcp reports those
// as isError results, whose text already names the remedy.
func describeCallError(name string, err error) string {
	if rpcErr, ok := api.AsRPCError(err); ok {
		return fmt.Sprintf("Fulcrum could not process the %s call (JSON-RPC error %d): %s",
			name, rpcErr.Code, rpcErr.Message)
	}
	var apiErr *api.Error
	if !errors.As(err, &apiErr) {
		return fmt.Sprintf("could not reach Fulcrum to call %s: %v", name, err)
	}

	switch apiErr.Code {
	case "unauthorized":
		return "this Fulcrum token is not valid any more — the user needs to mint a new one " +
			"at /settings/developer and re-register the server."
	case "rate_limited":
		return "Fulcrum is rate limiting this token; wait a moment before trying again."
	}
	return fmt.Sprintf("Fulcrum refused the %s call: %s", name, apiErr.Error())
}

// text is the ordinary success shape: one markdown block.
func text(body string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: body}}}
}

// failure reports a problem the MODEL should see and can act on. Returning a
// Go error instead would surface it as a transport fault, which the model
// cannot recover from and the user sees as "the server is broken".
func failure(format string, args ...any) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf(format, args...)}},
	}
}
