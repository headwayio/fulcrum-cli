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
