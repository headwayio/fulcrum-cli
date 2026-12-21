package agenthook

import (
	"bufio"
	"encoding/json"
	"io"
	"regexp"
	"strings"
	"time"
)

// Decisions made with an agent outside the app have to reach Fulcrum as
// notes, not stay in that agent's memory: the change the agent made to the
// plan is data every other agent and the in-app chat can read, but WHY it was
// made lives only in this conversation. The server asks for a decision note
// in its MCP instructions and after each change (crows-nest
// Mcp::DecisionCapture). This is the harness-side backstop: a Stop hook that
// notices the session changed a project's plan through Fulcrum and has not
// written a note since, and asks the agent, once, to record the decision
// behind it or say none was made.

// PlanTools are the Fulcrum tools whose success changes a project's plan, its
// cards or their estimates. Mirrors crows-nest's
// Mcp::DecisionCapture::PLAN_TOOLS; a tool missing here is only a missed
// reminder, never a wrong one.
var PlanTools = map[string]bool{
	"create_feature": true, "revise_feature": true, "update_feature": true, "update_estimate": true,
	"archive_feature": true, "restore_feature": true, "place_on_story_map": true,
	"update_dependencies": true, "update_tasks": true, "reassign_role": true,
	"create_release": true, "update_release": true, "move_release": true, "archive_release": true,
	"restore_release": true, "schedule_release": true,
	"create_phase": true, "update_phase": true, "delete_phase": true, "move_phase": true,
	"add_seat": true, "assign_seat": true, "update_seat": true, "set_seat_weeks": true, "remove_seat": true,
	"generate_staffing_plan": true, "update_allocations": true, "set_project_dates": true,
	"remove_all_staff": true, "unschedule_all": true,
	"schedule_project": true, "schedule_feature": true, "unschedule_feature": true,
	"update_project_settings": true,
}

// NoteTools record a note. Either one after a change counts as the agent
// having considered the decision behind it.
var NoteTools = map[string]bool{"propose_project_note": true, "revise_note_proposal": true}

// fulcrumTool takes the tool's own name out of a harness's spelling of it.
// Claude Code names an MCP tool mcp__<server>__<tool>, and `fulcrum mcp
// install` registers the server as "fulcrum"; OMP's spellings are accepted as
// in its telemetry hook. A bare name is accepted so a fixture reads plainly.
var fulcrumTool = regexp.MustCompile(`^(?:mcp__fulcrum__?|fulcrum__?)?([a-z_]+)$`)

// DecisionScan is what one read of a transcript says about plan changes and
// notes.
type DecisionScan struct {
	// PlanCalls counts every plan-changing Fulcrum call in the transcript.
	// The transcript is append-only, so the Nth call is always the Nth, which
	// is what lets "already asked about these" be a number.
	PlanCalls int
	// Unrecorded counts the plan-changing calls after the last note call.
	Unrecorded int
	// Tools names those calls, in order, without repeats.
	Tools []string
}

// ScanDecisions reads a transcript (either harness's JSONL) for the Fulcrum
// calls an agent made. Malformed lines are skipped, as ParseTranscript skips
// them.
func ScanDecisions(r io.Reader) DecisionScan {
	var scan DecisionScan
	seen := map[string]bool{}
	var log decisionLog
	reader := bufio.NewReader(r)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			log.read(line)
		}
		if err != nil {
			break
		}
	}
	for _, tool := range log.calls {
		switch {
		case NoteTools[tool]:
			scan.Unrecorded = 0
			scan.Tools = nil
			seen = map[string]bool{}
		case PlanTools[tool]:
			scan.PlanCalls++
			scan.Unrecorded++
			if !seen[tool] {
				seen[tool] = true
				scan.Tools = append(scan.Tools, tool)
			}
		}
	}
	return scan
}

func fulcrumName(name string) string {
	match := fulcrumTool.FindStringSubmatch(name)
	if match == nil {
		return ""
	}
	return match[1]
}

// Keep call order even when parallel tools finish out of order. A missing
// result keeps the old behaviour. Only a matching failure or no-op cancels
// the call. Never keep the arguments or result text in the log.
type decisionLog struct {
	calls   []string
	pending map[string]int
}

func (l *decisionLog) read(line []byte) {
	var record struct {
		Type    string
		Message struct {
			Role       string
			ToolCallID string
			IsError    bool
			Content    json.RawMessage
		}
	}
	if json.Unmarshal(line, &record) != nil {
		return
	}
	m := record.Message
	if record.Type == "message" && m.Role == "toolResult" {
		l.finish(m.ToolCallID, m.IsError, m.Content)
		return
	}
	assistant := record.Type == "assistant" || record.Type == "message" && m.Role == "assistant"
	if !assistant && record.Type != "user" {
		return
	}
	var blocks []struct {
		Type, Name, ID   string
		Input, Arguments map[string]any
		ToolUseID        string `json:"tool_use_id"`
		IsError          bool   `json:"is_error"`
		Content          json.RawMessage
	}
	if json.Unmarshal(m.Content, &blocks) != nil {
		return
	}
	for _, b := range blocks {
		if !assistant && b.Type == "tool_result" {
			l.finish(b.ToolUseID, b.IsError, b.Content)
			continue
		}
		if !assistant || (b.Type != "tool_use" && b.Type != "toolCall") {
			continue
		}
		tool := fulcrumName(b.Name)
		args := b.Input
		if b.Type == "toolCall" {
			args = b.Arguments
		}
		if !NoteTools[tool] && (!PlanTools[tool] || previewOrRead(tool, args)) {
			continue
		}
		if b.ID != "" {
			if l.pending == nil {
				l.pending = make(map[string]int)
			}
			l.pending[b.ID] = len(l.calls)
		}
		l.calls = append(l.calls, tool)
	}
}

// Mirror the defaults used by Fulcrum's MCP handlers.
func previewOrRead(tool string, args map[string]any) bool {
	switch tool {
	case "schedule_release":
		return args["confirm"] != true
	case "reassign_role":
		return args["preview"] != false
	case "update_project_settings":
		for k, v := range args {
			if k != "project" && v != nil {
				return false
			}
		}
		return true
	default:
		return args["preview"] == true
	}
}

func (l *decisionLog) finish(id string, failed bool, content json.RawMessage) {
	i, ok := l.pending[id]
	if !ok {
		return
	}
	delete(l.pending, id)
	var text string
	if json.Unmarshal(content, &text) != nil {
		var blocks []struct{ Text string }
		if json.Unmarshal(content, &blocks) == nil && len(blocks) > 0 {
			text = blocks[0].Text
		}
	}
	if failed || strings.HasPrefix(text, "Nothing to change:") || strings.HasPrefix(text, "Nothing to change —") {
		l.calls[i] = ""
	}
}

// DecisionsAskedThrough is how many of a session's plan calls the agent has
// already been asked about.
func (s *State) DecisionsAskedThrough(sessionRef string) int {
	if entry := s.Sessions[sessionRef]; entry != nil {
		return entry.DecisionsAskedThrough
	}
	return 0
}

// RecordDecisionsAsked notes that the agent was asked about the first
// `through` plan calls of the session, so the same ones never ask twice.
func (s *State) RecordDecisionsAsked(sessionRef string, through int, now time.Time) {
	entry := s.Sessions[sessionRef]
	if entry == nil {
		entry = &SessionState{}
		s.Sessions[sessionRef] = entry
	}
	if through > entry.DecisionsAskedThrough {
		entry.DecisionsAskedThrough = through
	}
	entry.UpdatedAt = now.UTC().Format(time.RFC3339)
}
