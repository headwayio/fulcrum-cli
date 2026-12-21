package agenthook

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

var transcriptNow = time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

// claudeCall is one assistant record calling tools, as Claude Code writes it.
func claudeCall(names ...string) string {
	blocks := make([]string, 0, len(names))
	for _, name := range names {
		blocks = append(blocks, `{"type":"tool_use","id":"t","name":"`+name+`","input":{}}`)
	}
	return `{"type":"assistant","message":{"id":"m","role":"assistant","content":[` + strings.Join(blocks, ",") + `]}}` + "\n"
}

// ompCall is the same in OMP's shape.
func ompCall(name string) string {
	return `{"type":"message","id":"r","message":{"role":"assistant","content":[{"type":"toolCall","name":"` + name + `","arguments":{}}]}}` + "\n"
}

func TestScanDecisionsCountsPlanChangesSinceTheLastNote(t *testing.T) {
	transcript := claudeCall("mcp__fulcrum__update_phase") +
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t","content":"Saved"}]}}` + "\n" +
		claudeCall("mcp__fulcrum__propose_project_note") +
		claudeCall("mcp__fulcrum__set_seat_weeks", "mcp__fulcrum__find_features", "Bash") +
		claudeCall("mcp__fulcrum__set_seat_weeks") +
		claudeCall("mcp__fulcrum__update_estimate")

	scan := ScanDecisions(strings.NewReader(transcript))

	if scan.PlanCalls != 4 || scan.Unrecorded != 3 {
		t.Errorf("counts: %+v", scan)
	}
	if want := []string{"set_seat_weeks", "update_estimate"}; !reflect.DeepEqual(scan.Tools, want) {
		t.Errorf("tools %v, want %v", scan.Tools, want)
	}
}

func TestScanDecisionsFindsNothingWhenANoteFollowsTheLastChange(t *testing.T) {
	transcript := claudeCall("mcp__fulcrum__create_release") + claudeCall("mcp__fulcrum__revise_note_proposal")

	if scan := ScanDecisions(strings.NewReader(transcript)); scan.Unrecorded != 0 || scan.PlanCalls != 1 {
		t.Errorf("a revised note counts as recording: %+v", scan)
	}
}

func TestScanDecisionsReadsOMPAndIgnoresOtherServersAndBadLines(t *testing.T) {
	transcript := ompCall("fulcrum__update_release") +
		"{not json\n" +
		claudeCall("mcp__other__update_phase") +
		`{"type":"user","message":{"content":"update_phase"}}` + "\n"

	scan := ScanDecisions(strings.NewReader(transcript))
	if scan.PlanCalls != 1 || !reflect.DeepEqual(scan.Tools, []string{"update_release"}) {
		t.Errorf("scan: %+v", scan)
	}
}

func TestDecisionsAskedNeverMovesBackwards(t *testing.T) {
	state := &State{Sessions: map[string]*SessionState{}}
	state.RecordDecisionsAsked("s", 4, transcriptNow)
	state.RecordDecisionsAsked("s", 2, transcriptNow)
	if got := state.DecisionsAskedThrough("s"); got != 4 {
		t.Errorf("asked through %d, want 4", got)
	}
	if got := state.DecisionsAskedThrough("other"); got != 0 {
		t.Errorf("unknown session: %d", got)
	}
}

func TestScanSkipsPreviewsAndSettingsReads(t *testing.T) {
	for _, tc := range []struct{ tool, apply string }{
		{"reassign_role", `{"preview":false}`},
		{"schedule_release", `{"confirm":true}`},
		{"schedule_project", `{"preview":false}`},
		{"update_project_settings", `{"scheduling_mode":"parallel"}`},
	} {
		for _, call := range []func(string) string{ompCall, func(n string) string { return claudeCall(n) }} {
			raw := call("mcp__fulcrum__" + tc.tool)
			preview := `{"project":"12"}`
			if tc.tool == "schedule_project" {
				preview = `{"preview":true}`
			}
			line := strings.Replace(raw, "{}", preview, 1) + strings.Replace(raw, "{}", tc.apply, 1)
			if scan := ScanDecisions(strings.NewReader(line)); scan.PlanCalls != 1 || scan.Unrecorded != 1 {
				t.Errorf("%s: %+v", line, scan)
			}
		}
	}
}

func TestScanMatchesResultsByID(t *testing.T) {
	transcript := strings.Replace(claudeCall("mcp__fulcrum__update_feature"), `"id":"t"`, `"id":"a"`, 1) +
		claudeCall("mcp__fulcrum__set_seat_weeks") +
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t","content":[{"type":"text","text":"Nothing to change: already there"}]},{"type":"tool_result","tool_use_id":"a","content":"Saved"}]}}` + "\n" +
		claudeCall("mcp__fulcrum__propose_project_note") +
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t","is_error":true,"content":"Denied"}]}}` + "\n" +
		`{"type":"message","message":{"role":"assistant","content":[{"type":"toolCall","id":"b","name":"fulcrum__update_feature","arguments":{}}]}}` + "\n" +
		`{"type":"message","message":{"role":"toolResult","toolCallId":"b","content":[{"type":"text","text":"Nothing to change — already there"}]}}`
	if scan := ScanDecisions(strings.NewReader(transcript)); scan.PlanCalls != 1 || scan.Unrecorded != 1 || !reflect.DeepEqual(scan.Tools, []string{"update_feature"}) {
		t.Errorf("%+v", scan)
	}
}
