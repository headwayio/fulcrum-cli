package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// decisionHook drives `fulcrum hook stop` with a Claude Code Stop payload on
// stdin and no pin, which is the ordinary state of a session that works on a
// project's plan rather than on a card.
type decisionHook struct {
	configDir  string
	transcript string
	env        map[string]string
}

func newDecisionHook(t *testing.T) *decisionHook {
	t.Helper()
	dir := t.TempDir()
	h := &decisionHook{configDir: filepath.Join(dir, "config"), transcript: filepath.Join(dir, "session.jsonl")}
	h.env = map[string]string{"FULCRUM_CONFIG_DIR": h.configDir, "FULCRUM_NO_KEYCHAIN": "1"}
	return h
}

func (h *decisionHook) write(t *testing.T, records ...string) {
	t.Helper()
	if err := os.WriteFile(h.transcript, []byte(strings.Join(records, "")), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (h *decisionHook) stop(t *testing.T, payload map[string]any) string {
	t.Helper()
	body := map[string]any{"session_id": "sess-plan", "transcript_path": h.transcript, "cwd": t.TempDir(),
		"hook_event_name": "Stop"}
	for key, value := range payload {
		body[key] = value
	}
	encoded, _ := json.Marshal(body)
	var stdout, stderr bytes.Buffer
	app := &App{Stdout: &stdout, Stderr: &stderr, Stdin: bytes.NewReader(encoded), Version: "test",
		Getenv: func(key string) string { return h.env[key] }}
	if code := app.Main([]string{"hook", "stop"}); code != 0 {
		t.Fatalf("a hook must never fail the session: exit %d, stderr %q", code, stderr.String())
	}
	return stdout.String()
}

func call(name string) string {
	return `{"type":"assistant","message":{"id":"m-` + name + `","role":"assistant","content":[{"type":"tool_use","id":"t","name":"mcp__fulcrum__` + name + `","input":{}}]}}` + "\n"
}

func blockReason(t *testing.T, out string) string {
	t.Helper()
	if strings.TrimSpace(out) == "" {
		return ""
	}
	var answer struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(out), &answer); err != nil || answer.Decision != "block" {
		t.Fatalf("not Claude Code's Stop block: %q (%v)", out, err)
	}
	return answer.Reason
}

func TestHookStopAsksOnceForTheDecisionBehindAPlanChange(t *testing.T) {
	h := newDecisionHook(t)
	h.write(t, call("update_phase"), call("set_seat_weeks"))

	reason := blockReason(t, h.stop(t, nil))
	for _, want := range []string{"update_phase, set_seat_weeks", "propose_project_note (kind: decision)",
		"which earlier note it replaces", "If no decision was made, say so", decisionPromptEnv + "=off"} {
		if !strings.Contains(reason, want) {
			t.Errorf("reason missing %q: %s", want, reason)
		}
	}

	// The same calls never ask twice, whatever the agent answered.
	if out := h.stop(t, nil); out != "" {
		t.Errorf("asked again about the same calls: %q", out)
	}

	// A new change after that asks again.
	h.write(t, call("update_phase"), call("set_seat_weeks"), call("update_estimate"))
	if reason := blockReason(t, h.stop(t, nil)); !strings.Contains(reason, "update_estimate") {
		t.Errorf("a later change was not asked about: %q", reason)
	}
}

func TestHookStopDoesNotAskWhenANoteFollowsTheChange(t *testing.T) {
	h := newDecisionHook(t)
	h.write(t, call("update_release"), call("propose_project_note"), call("find_features"))

	if out := h.stop(t, nil); out != "" {
		t.Errorf("asked although a note was written: %q", out)
	}
}

func TestHookStopNeverAsksASubagentALoopOrAnOptedOutSession(t *testing.T) {
	for name, tc := range map[string]struct {
		payload map[string]any
		env     string
	}{
		"subagent stop":   {payload: map[string]any{"hook_event_name": "SubagentStop", "agent_id": "a-1"}},
		"already blocked": {payload: map[string]any{"stop_hook_active": true}},
		"opted out":       {env: "off"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newDecisionHook(t)
			if tc.env != "" {
				h.env[decisionPromptEnv] = tc.env
			}
			h.write(t, call("update_phase"))
			if out := h.stop(t, tc.payload); out != "" {
				t.Errorf("asked: %q", out)
			}
		})
	}
}

// Failing open: a state that cannot be saved means no block, because a block
// the hook cannot remember would repeat on every turn.
func TestHookStopDoesNotAskWhenItCannotRememberAsking(t *testing.T) {
	h := newDecisionHook(t)
	h.write(t, call("update_phase"))
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.env["FULCRUM_CONFIG_DIR"] = filepath.Join(blocker, "config")

	if out := h.stop(t, nil); out != "" {
		t.Errorf("blocked without being able to save: %q", out)
	}
}
