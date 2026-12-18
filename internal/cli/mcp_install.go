package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/headwayio/fulcrum-cli/internal/mcpinstall"
	"github.com/headwayio/fulcrum-cli/internal/projectctx"
)

func (a *App) mcpInstallCmd() *cobra.Command {
	var dir, target string
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Register `fulcrum mcp` with the coding harnesses in this project",
		Long: "Writes the Model Context Protocol server entry so Claude Code, Codex,\n" +
			"Kimi Code and OMP can reach Fulcrum from this checkout, and registers the\n" +
			"hook that records what an agent spends on a card.\n\n" +
			"The server entries are PROJECT-scoped (.mcp.json, which OMP reads too,\n" +
			".codex/config.toml and .kimi-code/mcp.json), so a teammate who clones the\n" +
			"repository gets the server without setting anything up. The telemetry\n" +
			"hooks are deliberately NOT shared that way — Claude Code's goes in\n" +
			".claude/settings.local.json and OMP's in ~/.omp/agent/hooks/post/ —\n" +
			"because they name this machine's own binary.\n\n" +
			"The bridge itself tells every agent it serves how to use the project's\n" +
			"shared knowledge — check accepted project notes and context documents\n" +
			"before making a call, and propose a note when a rule is stated, a choice is\n" +
			"made, or a non-obvious failure is explained. Those are MCP server\n" +
			"instructions, sent when the harness connects, so nothing is written into\n" +
			"CLAUDE.md or AGENTS.md for them, and they follow the tools the server has.\n" +
			"Among them: record each decision the person makes as a decision note. Claude\n" +
			"Code's Stop hook backs that up, asking once when the session changed a\n" +
			"project's plan and wrote no note (FULCRUM_DECISION_PROMPT=off turns it off).\n\n" +
			"An entry that already exists is left exactly as it is.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.runMCPInstall(dir, target)
		},
	}
	cmd.Flags().StringVar(&dir, "dir", ".", "project directory to install into")
	cmd.Flags().StringVar(&target, "target", "",
		"comma-separated harnesses ("+strings.Join(mcpinstall.AllTargets, ", ")+"); default is all")
	return cmd
}

func (a *App) runMCPInstall(dir, target string) error {
	projectDir, err := filepath.Abs(dir)
	if err != nil {
		return exitf(ExitError, "%v", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return exitf(ExitError, "cannot find your home directory: %v", err)
	}

	executable, err := installableSelf()
	if err != nil {
		return exitf(ExitError, "cannot determine this binary's path: %v", err)
	}

	targets := mcpinstall.AllTargets
	if strings.TrimSpace(target) != "" {
		targets = strings.Split(strings.ReplaceAll(target, " ", ""), ",")
	}

	results, err := mcpinstall.Install(targets, mcpinstall.Options{
		ProjectDir: projectDir,
		Command:    executable,
		Args:       []string{"mcp"},
		HomeDir:    home,
	})
	if err != nil {
		return exitf(ExitError, "%v", err)
	}

	for _, result := range results {
		switch {
		case result.Changed:
			fmt.Fprintf(a.Stdout, "registered with %s → %s\n", result.Target, display(result.Path, home))
		default:
			fmt.Fprintf(a.Stdout, "%s: %s (%s)\n", result.Target, result.Note, display(result.Path, home))
		}
	}

	// Hooks are the ONLY way token counts are ever recorded — no harness
	// exposes its usage to the model, so no tool could report it. Installing
	// the server without them would write config that posts into a void.
	hookResults, err := mcpinstall.InstallHooks(targets, mcpinstall.Options{
		ProjectDir: projectDir,
		Command:    executable,
		HomeDir:    home,
	})
	if err != nil {
		return exitf(ExitError, "%v", err)
	}
	for _, result := range hookResults {
		switch {
		case result.Changed:
			fmt.Fprintf(a.Stdout, "recording agent time and tokens from %s → %s\n",
				result.Target, display(result.Path, home))
		case result.Path == "":
			fmt.Fprintf(a.Stdout, "%s: %s\n", result.Target, result.Note)
		default:
			fmt.Fprintf(a.Stdout, "%s: %s (%s)\n", result.Target, result.Note, display(result.Path, home))
		}
	}

	// Say plainly whether the tools will be able to work out the project on
	// their own, because the answer changes what the developer has to type at
	// their agent for the rest of the day.
	local, _ := projectctx.Resolve(projectDir)
	if local == nil {
		fmt.Fprintf(a.Stdout,
			"\nThis checkout has no Fulcrum project linked yet, so the tools will ask you to\n"+
				"name a project. Run `fulcrum context --project <name>` to link one.\n")
	} else {
		fmt.Fprintf(a.Stdout, "\nThis checkout is project %s (id %d); the tools will use it by default.\n",
			local.ProjectName, local.ProjectID)
	}
	return nil
}

func display(path, home string) string {
	if home != "" && strings.HasPrefix(path, home+string(filepath.Separator)) {
		return "~" + path[len(home):]
	}
	return path
}
