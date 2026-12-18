package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/headwayio/fulcrum-cli/internal/agenthook"
)

// decisionPromptEnv turns the Stop hook's decision prompt off: "off", "0",
// "false" or "no". Telemetry is unaffected.
const decisionPromptEnv = "FULCRUM_DECISION_PROMPT"

// askForDecisions is the Stop hook's backstop for decisions (see
// agenthook/decisions.go). When the session's transcript shows a Fulcrum call
// that changed a project's plan with no note written after it, it answers
// Claude Code with a block, which keeps the agent going for one more step
// with the reason as its instruction: record the decision behind the change,
// or say none was made.
//
// IT FAILS OPEN on every path. Anything it cannot read, decide or save ends
// in no block at all, because a Stop hook that blocks without being able to
// remember that it did would block again on the next turn, and the one after.
// It never blocks a subagent's stop, nor a Stop that a hook already continued
// (stop_hook_active), and asks about the same calls only once: how many it
// has asked about is kept in the telemetry state, per session.
func (a *App) askForDecisions(payload hookPayload, transcriptPath, sessionRef string) {
	if payload.AgentID != "" || payload.HookEventName == "SubagentStop" || payload.StopHookActive {
		return
	}
	switch strings.ToLower(strings.TrimSpace(a.getenv(decisionPromptEnv))) {
	case "off", "0", "false", "no":
		return
	}
	if transcriptPath == "" || sessionRef == "" {
		return
	}
	stateDir, err := a.configDir()
	if err != nil {
		return
	}
	file, err := os.Open(transcriptPath)
	if err != nil {
		return
	}
	scan := agenthook.ScanDecisions(file)
	file.Close()
	if scan.Unrecorded == 0 {
		return
	}

	state := agenthook.LoadState(stateDir)
	if scan.PlanCalls <= state.DecisionsAskedThrough(sessionRef) {
		return
	}
	now := time.Now()
	state.RecordDecisionsAsked(sessionRef, scan.PlanCalls, now)
	if err := state.Save(stateDir, now); err != nil {
		fmt.Fprintf(a.Stderr, "fulcrum: could not save the decision prompt state, so not asking: %v\n", err)
		return
	}

	encoded, err := json.Marshal(map[string]string{"decision": "block", "reason": decisionReason(scan)})
	if err != nil {
		return
	}
	fmt.Fprintln(a.Stdout, string(encoded))
}

func decisionReason(scan agenthook.DecisionScan) string {
	return "This session changed a Fulcrum project's plan (" + strings.Join(scan.Tools, ", ") + ") and has " +
		"written no project note since. Other agents and Fulcrum's in-app chat can see the change but not " +
		"why it was made. If it carried out a decision the person made, record it now with " +
		"propose_project_note (kind: decision): what was decided, why, the person's own words, and which " +
		"earlier note it replaces. Record the decision, not a transcript. If no decision was made, say so " +
		"in one line and stop. (Asked once by `fulcrum hook stop`; " + decisionPromptEnv + "=off turns this off.)"
}
