package mcpserver

import (
	"strings"

	"github.com/headwayio/fulcrum-cli/internal/api"
)

// Instructions is what the bridge tells a connecting harness about using the
// project's shared knowledge (crows-nest FULC-120/121). Harnesses show MCP
// server instructions to the model beside the tools, so this reaches Claude
// Code, Codex, Kimi Code and OMP alike without `fulcrum mcp install` writing
// a word into anybody's CLAUDE.md or AGENTS.md.
//
// Each line names tools, so each is included only when the server's
// catalogue actually has them: a bridge talking to a deploy without project
// notes says nothing about them rather than steering the model at a tool it
// cannot call. Returns "" when none apply.
func Instructions(definitions []api.ToolDefinition) string {
	has := map[string]bool{}
	for _, definition := range definitions {
		has[definition.Name] = true
	}

	var lines []string
	notes := has["propose_project_note"] && has["search_project_notes"]
	documents := has["list_context_documents"] && has["get_context_document"]
	if !notes && !documents {
		return ""
	}

	lines = append(lines, "The Fulcrum project, not your local memory, is where this team keeps what it knows about the work.")
	switch {
	case notes && documents:
		lines = append(lines, "- Before you make a call the team may already have made, check: search_project_notes for decisions, "+
			"gotchas, instructions and conventions a person accepted, and list_context_documents / get_context_document "+
			"for the project's shared documents.")
	case notes:
		lines = append(lines, "- Before you make a call the team may already have made, check search_project_notes for decisions, "+
			"gotchas, instructions and conventions a person accepted.")
	default:
		lines = append(lines, "- Before you make a call the team may already have made, check the project's shared documents with "+
			"list_context_documents and get_context_document.")
	}
	if notes {
		lines = append(lines,
			"- Call propose_project_note when the person you work with states a rule (\"always…\", \"never…\"), when a "+
				"choice between options is made and the reason matters, or when you find the cause of a non-obvious "+
				"failure. Write it for a teammate who was not there: what, and why.",
			"- Record each decision the person makes about a project at the time it is made: propose_project_note "+
				"with kind \"decision\", saying what was decided, why, their own words, and which earlier note it "+
				"replaces. Other agents and Fulcrum's in-app chat read these notes; they cannot read this conversation. "+
				"Record decisions and findings, not a transcript: a change to the plan, the cards or their estimates is "+
				"already visible as data, so a note about one is worth writing for the reason behind it.",
			"- Facts about one person's machine, setup or preferences stay in your local memory, not in Fulcrum.")
	}
	documentProposals := documents && has["propose_context_document_change"]
	if documentProposals {
		lines = append(lines, "- To change a shared document, propose its whole new content with propose_context_document_change, "+
			"quoting the digest get_context_document gave. A document mirrored from a repository is changed in that repository.")
	}

	// A proposal is NOT private until it is accepted: only agents are kept
	// from an unaccepted one, and every member who can open the project reads
	// it on the review page. The cause of a non-obvious failure — the very
	// thing a note is asked for — is often a connection string or a token, so
	// the warning travels with every way of proposing.
	if what := proposalKinds(notes, documentProposals); what != "" {
		lines = append(lines, "- Never put secrets, credentials, tokens or personal data in "+what+". "+
			"Anyone on the project can read a proposal before it is accepted.")
	}
	return strings.Join(lines, "\n")
}

func proposalKinds(notes, documentProposals bool) string {
	switch {
	case notes && documentProposals:
		return "a note or a document proposal"
	case notes:
		return "a note"
	case documentProposals:
		return "a document proposal"
	}
	return ""
}
