package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/headwayio/fulcrum-cli/internal/api"
	"github.com/headwayio/fulcrum-cli/internal/contextdocs"
	"github.com/headwayio/fulcrum-cli/internal/projectctx"
)

// The project's shared context documents (FULC-120): what CI mirrors up from
// a repository, and what a developer pulls down to read and proposes back.
// Every document has one source — a repository file is only ever pushed, a
// document written in Fulcrum only ever proposed — so nothing here syncs both
// ways.
func (a *App) docsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "docs",
		Short: "Mirror repository files into a project's Context tab, and propose edits to its documents",
	}
	cmd.AddCommand(a.docsPushCmd(), a.docsPullCmd(), a.docsProposeCmd())
	return cmd
}

func (a *App) docsPushCmd() *cobra.Command {
	var project, dir, configPath, repository, commit string
	var yes, dryRun, replaceOthers bool
	cmd := &cobra.Command{
		Use:   "push",
		Short: "Mirror the files " + contextdocs.ConfigFile + " lists into the project's Context tab",
		Long: "Reads " + contextdocs.ConfigFile + " at the repository root and sends the files it\n" +
			"lists to the project, where they appear read-only on the Context tab and in\n" +
			"what the estimator and every connected agent read.\n\n" +
			"Run it from CI on every merge to main, so the documents match what is\n" +
			"deployed:\n\n" +
			"  fulcrum docs push --yes\n\n" +
			"A push REPLACES the project's repo-mirrored set: a file this push no longer\n" +
			"names is archived in Fulcrum, and a file whose content did not change gets\n" +
			"no new revision. What will be archived is listed before anything is sent.\n" +
			"A listed path that does not exist, a glob that matches nothing, or a file\n" +
			"over 512 KB stops the push before anything is sent.\n\n" +
			"The set is the project's, not the repository's: documents another\n" +
			"repository mirrored into the same project would be archived or overwritten\n" +
			"too, so the push stops and names them. --replace-other-repositories goes\n" +
			"ahead anyway.\n\n" +
			"Only the repository's own files are read. A glob matches the files git\n" +
			"tracks, so an ignored or untracked file in the checkout is not sent, and a\n" +
			"wildcard never matches a name that begins with a dot unless the pattern\n" +
			"spells the dot out (\".github/*.md\"). In a git repository a glob needs git\n" +
			"on PATH; without it the push stops, and files listed by name still go. A\n" +
			"symbolic link is followed only when it is listed by its exact path and\n" +
			"leads to a file inside the repository. Nothing under .git, .fulcrum,\n" +
			"node_modules or vendor is sent, however the directory's name is capitalised.\n\n" +
			"The config (commit it):\n\n" +
			"  {\n" +
			"    \"project\": 44,\n" +
			"    \"documents\": [\n" +
			"      \"CLAUDE.md\",\n" +
			"      {\"path\": \"AGENTS.md\", \"title\": \"Agent rules\"},\n" +
			"      \"docs/decisions/**/*.md\"\n" +
			"    ]\n" +
			"  }\n\n" +
			"The project comes from --project, then the config, then a linked checkout.\n" +
			"The repository and commit come from GITHUB_REPOSITORY and GITHUB_SHA when CI\n" +
			"sets them, otherwise from git. The token needs the projects permission.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.runDocsPush(dir, configPath, project, repository, commit, yes, dryRun, replaceOthers)
		},
	}
	cmd.Flags().StringVar(&project, "project", "", "project id or unambiguous name")
	cmd.Flags().StringVar(&dir, "dir", ".", "repository root")
	cmd.Flags().StringVar(&configPath, "config", "", "config file (default <dir>/"+contextdocs.ConfigFile+")")
	cmd.Flags().StringVar(&repository, "repository", "", "repository name to record (default from CI or git)")
	cmd.Flags().StringVar(&commit, "commit", "", "commit to record (default from CI or git)")
	cmd.Flags().BoolVar(&yes, "yes", false, "push without prompting (CI)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show what would be sent and stop, without asking the server")
	cmd.Flags().BoolVar(&replaceOthers, "replace-other-repositories", false,
		"also archive or overwrite documents another repository mirrored into this project")
	return cmd
}

func (a *App) runDocsPush(dir, configPath, projectRef, repository, commit string, yes, dryRun, replaceOthers bool) error {
	if configPath == "" {
		configPath = filepath.Join(dir, contextdocs.ConfigFile)
	}
	config, err := contextdocs.LoadConfig(configPath)
	if err != nil {
		return exitf(ExitError, "%v", err)
	}
	files, err := contextdocs.Collect(dir, config)
	if err != nil {
		return exitf(ExitError, "%v", err)
	}

	// a.getenv, not the a.Getenv field: only the test harness sets the field,
	// and the real binary's nil one crashed every `docs push`.
	detectedRepository, detectedCommit := contextdocs.Origin(dir, a.getenv)
	if repository == "" {
		repository = detectedRepository
	}
	if commit == "" {
		commit = detectedCommit
	}

	commitLabel := "no commit"
	if commit != "" {
		commitLabel = shortSHA(commit)
	}
	fmt.Fprintf(a.Stdout, "Mirror %d files from %s @ %s:\n", len(files), repository, commitLabel)
	width := 0
	for _, file := range files {
		width = max(width, len(file.Path))
	}
	for _, file := range files {
		title := ""
		if file.Title != "" {
			title = fmt.Sprintf("  %q", file.Title)
		}
		fmt.Fprintf(a.Stdout, "  %-*s  %8s  %.12s%s\n", width, file.Path, humanBytes(len(file.Content)),
			contextdocs.Digest(file.Content), title)
	}
	fmt.Fprintln(a.Stdout, "This replaces the project's repo-mirrored documents: one this push no longer names is archived.")
	fmt.Fprintln(a.Stdout, "The contents of these files are everything that would be sent — nothing else leaves this machine.")

	if dryRun {
		fmt.Fprintln(a.Stdout, "Dry run: nothing pushed, and Fulcrum was not asked what this would archive.")
		return nil
	}

	client, project, err := a.docsProject(dir, firstNonEmpty(projectRef, config.Project), "")
	if err != nil {
		return err
	}

	// The mirrored set is the project's, not the repository's, and there is
	// no unarchive. A current server refuses a push from a repository other
	// than the one already mirrored; an older one replaces the set whoever
	// pushed. Either way, read what is there first: say what this push would
	// archive while a person (or a CI log) can still see it, and stop on
	// another repository's documents here, with their names, rather than
	// leave it to the server.
	existing, err := client.ContextDocuments(background(), project.ID)
	if err != nil {
		return wrapAPIError(err)
	}
	leftOut, others := mirrorEffects(existing, files, repository)
	if len(others) > 0 && !replaceOthers {
		fmt.Fprintf(a.Stderr, "Project %d (%s) already mirrors documents from another repository:\n", project.ID, project.Name)
		printMirrored(a.Stderr, others, true)
		return exitf(ExitError,
			"this push from %s would archive or overwrite them — a push replaces every repo-mirrored document on the project.\n"+
				"       Nothing was sent. If it is the same repository under another name, say so with --repository;\n"+
				"       to replace them anyway, pass --replace-other-repositories",
			printable(repository))
	}
	if len(others) > 0 {
		fmt.Fprintf(a.Stdout, "Replaces %s another repository mirrored (--replace-other-repositories):\n", documentCount(len(others)))
		printMirrored(a.Stdout, others, true)
	}
	if len(leftOut) > 0 {
		fmt.Fprintf(a.Stdout, "Archives %s this push no longer names:\n", documentCount(len(leftOut)))
		printMirrored(a.Stdout, leftOut, false)
	}

	if !yes && !a.confirm(fmt.Sprintf("Mirror into project %d (%s)?", project.ID, project.Name)) {
		fmt.Fprintln(a.Stdout, "Nothing pushed.")
		return nil
	}

	documents := make([]api.MirrorDocument, 0, len(files))
	for _, file := range files {
		documents = append(documents, api.MirrorDocument{Path: file.Path, Title: file.Title, Content: file.Content})
	}
	receipt, err := client.MirrorContextDocuments(background(), project.ID, repository, commit, documents, replaceOthers)
	if err != nil {
		return wrapAPIError(err)
	}
	fmt.Fprintf(a.Stdout, "Mirrored into project %d: %d created, %d updated, %d unchanged, %d archived.\n",
		receipt.ProjectID, receipt.Created, receipt.Updated, receipt.Unchanged, receipt.Archived)
	return nil
}

// mirrorEffects reads what a push would do to the documents a project already
// mirrors. leftOut are this repository's own documents the push no longer
// names: archiving them is the push doing what it says. others came from a
// different repository (or none was recorded); a project holds one mirrored
// set, so every one of them would be archived, or overwritten where the paths
// coincide. Repository names are compared as GitHub and the server compare
// them, without regard to case.
func mirrorEffects(existing []api.ContextDocument, files []contextdocs.File, repository string) (leftOut, others []api.ContextDocument) {
	pushed := map[string]bool{}
	for _, file := range files {
		pushed[file.Path] = true
	}
	for _, document := range existing {
		if document.Source != "repo" {
			continue
		}
		switch {
		case !strings.EqualFold(stringOr(document.Repository, ""), repository):
			others = append(others, document)
		case !pushed[stringOr(document.Path, "")]:
			leftOut = append(leftOut, document)
		}
	}
	byPath := func(documents []api.ContextDocument) {
		sort.SliceStable(documents, func(i, j int) bool {
			left, right := documents[i], documents[j]
			if l, r := stringOr(left.Repository, ""), stringOr(right.Repository, ""); l != r {
				return l < r
			}
			return stringOr(left.Path, "") < stringOr(right.Path, "")
		})
	}
	byPath(leftOut)
	byPath(others)
	return leftOut, others
}

// printMirrored lists mirrored documents by path, with the repository each
// came from when that is the point of the list.
func printMirrored(out io.Writer, documents []api.ContextDocument, withRepository bool) {
	for _, document := range documents {
		from := ""
		if withRepository {
			from = "  from " + printable(stringOr(document.Repository, "an unnamed repository"))
		}
		fmt.Fprintf(out, "  %s  %q%s\n", printable(stringOr(document.Path, document.Slug)), document.Title, from)
	}
}

func documentCount(n int) string {
	if n == 1 {
		return "1 document"
	}
	return fmt.Sprintf("%d documents", n)
}

func stringOr(value *string, fallback string) string {
	if value == nil || *value == "" {
		return fallback
	}
	return *value
}

// printable keeps text the server supplied from reaching the terminal raw: a
// path or repository name with a control character in it is shown quoted.
func printable(text string) string {
	for _, r := range text {
		if !unicode.IsPrint(r) {
			return strconv.Quote(text)
		}
	}
	return text
}

func (a *App) docsPullCmd() *cobra.Command {
	var project, dir string
	cmd := &cobra.Command{
		Use:   "pull",
		Short: "Write the project's context documents into ./" + ContextDir + "/" + contextdocs.Dir,
		Long: "Writes each document written in Fulcrum, and the generated project digest,\n" +
			"to " + ContextDir + "/" + contextdocs.Dir + "/<slug>.md for you and your agent to read.\n" +
			"`fulcrum context` does this too.\n\n" +
			"A file you edited is never overwritten: propose it with\n" +
			"`fulcrum docs propose`, or delete it to take the project's version. A file\n" +
			"you did not edit is removed once its document is archived in Fulcrum.\n" +
			"Documents mirrored from a repository are not written — their source is that\n" +
			"repository.\n\n" +
			"The documents are the agency's, and the repository may be a client's, so\n" +
			ContextDir + "/ is added to .gitignore before anything is written.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, project, err := a.docsProject(dir, project, "")
			if err != nil {
				return err
			}
			documents, err := client.ContextDocuments(background(), project.ID)
			if err != nil {
				return wrapAPIError(err)
			}
			return a.writeContextDocuments(documents, project.ID, dir)
		},
	}
	cmd.Flags().StringVar(&project, "project", "", "project id or unambiguous name (default: the linked checkout's)")
	cmd.Flags().StringVar(&dir, "dir", ".", "project directory to write into")
	return cmd
}

// writeContextDocuments writes the project's documents into
// <into>/.fulcrum/context and removes the ones Fulcrum no longer has. It only
// replaces or removes files a pull wrote and nobody edited since.
func (a *App) writeContextDocuments(documents []api.ContextDocument, projectID int64, into string) error {
	dir := filepath.Join(into, ContextDir, contextdocs.Dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return exitf(ExitError, "create %s: %v", dir, err)
	}

	// Before the first document lands: these are the agency's documents and
	// the checkout may be a client's, so they must never be one `git add -A`
	// from a commit. `fulcrum context` has already done this; `docs pull` in
	// a checkout where it never ran has not. If the entry cannot be added,
	// no document is written: a warning above files that are about to be
	// committed is not the same promise.
	ignored, err := ensureGitignore(into)
	if err != nil {
		return exitf(ExitError, "could not add %s/ to .gitignore, so no document was written: %v", ContextDir, err)
	}
	if ignored {
		fmt.Fprintf(a.Stdout, "added %s/ to .gitignore\n", ContextDir)
	}
	display := func(slug string) string { return filepath.Join(ContextDir, contextdocs.Dir, slug+".md") }

	keep := map[string]bool{}
	written, mirrored := 0, 0
	for _, document := range documents {
		if document.Source == "repo" {
			mirrored++
			continue
		}
		if !contextdocs.SafeSlug(document.Slug) {
			fmt.Fprintf(a.Stderr, "skipped a document with an unexpected slug %q\n", document.Slug)
			continue
		}
		keep[document.Slug] = true
		file := filepath.Join(dir, document.Slug+".md")

		if existing, readErr := contextdocs.Read(file); readErr == nil {
			switch {
			case !existing.Pulled:
				fmt.Fprintf(a.Stderr, "kept %s — you wrote it here, so the project's %q was not written over it\n",
					display(document.Slug), document.Title)
				continue
			case existing.Edited() && existing.Digest != document.Digest:
				fmt.Fprintf(a.Stderr, "kept %s — edited here AND changed in Fulcrum (now revision %d); propose yours or delete it to take theirs\n",
					display(document.Slug), document.Version)
				continue
			case existing.Edited():
				fmt.Fprintf(a.Stdout, "kept %s — edited here; `fulcrum docs propose %s` when it is ready\n",
					display(document.Slug), display(document.Slug))
				continue
			case existing.Digest == document.Digest && existing.Version == document.Version:
				continue
			}
		}

		body := contextdocs.Render(projectID, document.Slug, document.Title, document.Source,
			document.Version, document.Digest, document.Content)
		if err := contextdocs.Write(file, body); err != nil {
			return exitf(ExitError, "write %s: %v", display(document.Slug), err)
		}
		written++
		fmt.Fprintf(a.Stdout, "wrote %s (%s, revision %d)\n", display(document.Slug), printable(document.Title), document.Version)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return exitf(ExitError, "read %s: %v", dir, err)
	}
	for _, entry := range entries {
		slug, isMarkdown := strings.CutSuffix(entry.Name(), ".md")
		if entry.IsDir() || !isMarkdown || keep[slug] {
			continue
		}
		file := filepath.Join(dir, entry.Name())
		existing, readErr := contextdocs.Read(file)
		if readErr != nil || !existing.Pulled {
			continue
		}
		if existing.Edited() {
			fmt.Fprintf(a.Stderr, "kept %s — edited here, but Fulcrum no longer has it; propose it as a new document or delete it\n",
				display(slug))
			continue
		}
		if err := os.Remove(file); err != nil {
			return exitf(ExitError, "remove %s: %v", display(slug), err)
		}
		fmt.Fprintf(a.Stdout, "removed %s — archived in Fulcrum\n", display(slug))
	}

	if written == 0 && len(keep) > 0 {
		fmt.Fprintf(a.Stdout, "%s is up to date (%d documents)\n", filepath.Join(ContextDir, contextdocs.Dir), len(keep))
	}
	if mirrored > 0 {
		fmt.Fprintf(a.Stdout, "skipped %d mirrored from a repository — read them in that repository or with get_context_document\n", mirrored)
	}
	return nil
}

func (a *App) docsProposeCmd() *cobra.Command {
	var project, note, title string
	var yes, dryRun bool
	cmd := &cobra.Command{
		Use:   "propose <file>",
		Short: "Propose your edit to a context document, for a person to apply",
		Long: "Sends the whole content of a file in " + ContextDir + "/" + contextdocs.Dir + " — minus its\n" +
			"frontmatter — as a proposed new version of that document, with the digest\n" +
			"it was pulled at so the reviewer can tell it was made against the current\n" +
			"version. Nothing changes until a person applies it on the Context tab.\n\n" +
			"A markdown file with no pulled frontmatter proposes a NEW document, titled\n" +
			"by --title, else its first heading, else its file name.\n\n" +
			"The generated project digest cannot be proposed to; propose a project note\n" +
			"instead.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.runDocsPropose(args[0], project, note, title, yes, dryRun)
		},
	}
	cmd.Flags().StringVar(&project, "project", "", "project id or unambiguous name (default: the file's, then the linked checkout's)")
	cmd.Flags().StringVar(&note, "note", "", "one line telling the reviewer why")
	cmd.Flags().StringVar(&title, "title", "", "title for a new document")
	cmd.Flags().BoolVar(&yes, "yes", false, "propose without prompting")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show what would be sent and stop")
	return cmd
}

func (a *App) runDocsPropose(file, projectRef, note, title string, yes, dryRun bool) error {
	local, err := contextdocs.Read(file)
	if err != nil {
		return exitf(ExitError, "read %s: %v", file, err)
	}

	document, baseDigest, content := local.Slug, local.Digest, local.Body
	switch {
	case local.Pulled && local.Source == "generated":
		return exitf(ExitError, "%s is generated by Fulcrum and cannot be edited — propose a project note instead", local.Title)
	case local.Pulled && local.Source == "repo":
		return exitf(ExitError, "%s comes from a repository — change it there", local.Title)
	case local.Pulled && !local.Edited():
		fmt.Fprintf(a.Stdout, "%s is unchanged since it was pulled; nothing to propose.\n", file)
		return nil
	case !local.Pulled:
		document = firstNonEmpty(strings.TrimSpace(title), contextdocs.FirstHeading(content),
			strings.TrimSuffix(filepath.Base(file), filepath.Ext(file)))
		baseDigest = ""
	}
	if strings.TrimSpace(content) == "" {
		return exitf(ExitError, "%s is empty — a proposal carries the document's whole new content", file)
	}
	if len(content) > contextdocs.MaxDocumentBytes {
		return exitf(ExitError, "%s is %d KB; Fulcrum takes at most %d KB per document",
			file, len(content)/1024, contextdocs.MaxDocumentBytes/1024)
	}

	if local.Pulled {
		fmt.Fprintf(a.Stdout, "Propose a new version of %s (pulled at revision %d, digest %.12s…): %s, %d lines.\n",
			local.Title, local.Version, baseDigest, humanBytes(len(content)), strings.Count(content, "\n"))
	} else {
		fmt.Fprintf(a.Stdout, "Propose a NEW document, %q: %s, %d lines.\n",
			document, humanBytes(len(content)), strings.Count(content, "\n"))
	}
	if note != "" {
		fmt.Fprintf(a.Stdout, "Note: %s\n", note)
	}
	fmt.Fprintln(a.Stdout, "The file below its frontmatter is everything that would be sent; nothing changes until a person applies it.")

	if dryRun {
		payload := map[string]any{"document": document, "content": content}
		if baseDigest != "" {
			payload["base_digest"] = baseDigest
		}
		if note != "" {
			payload["note"] = note
		}
		encoded, _ := json.MarshalIndent(payload, "", "  ")
		fmt.Fprintln(a.Stdout, string(encoded))
		fmt.Fprintln(a.Stdout, "Dry run: nothing proposed.")
		return nil
	}

	client, project, err := a.docsProject(filepath.Dir(file), projectRef, local.Project)
	if err != nil {
		return err
	}
	if !yes && !a.confirm(fmt.Sprintf("Propose to project %d (%s)?", project.ID, project.Name)) {
		fmt.Fprintln(a.Stdout, "Nothing proposed.")
		return nil
	}

	receipt, err := client.ProposeContextDocument(background(), project.ID, document, content, baseDigest, note)
	if err != nil {
		return wrapAPIError(err)
	}
	what := "an edit to " + printable(receipt.Document)
	if receipt.NewDocument {
		what = "a new document, " + printable(receipt.Document)
	}
	fmt.Fprintf(a.Stdout, "Proposed %s (proposal #%d). A person applies or rejects it on the project's Context tab; nothing changed yet.\n",
		what, receipt.ID)
	if receipt.Stale {
		fmt.Fprintln(a.Stdout, "It was not made against the current version, so the reviewer sees it flagged.")
	}
	return nil
}

// docsProject resolves the project to act on: an explicit reference, then
// one the caller already knows (the config's, a file's frontmatter), then the
// checkout's linked project.
func (a *App) docsProject(dir, ref, fallback string) (*api.Client, *api.Project, error) {
	resolved, err := a.resolveConfig()
	if err != nil {
		return nil, nil, err
	}
	client, err := a.client(resolved)
	if err != nil {
		return nil, nil, err
	}
	ref = firstNonEmpty(ref, fallback)
	if ref == "" {
		if local, _ := projectctx.Resolve(dir); local != nil {
			ref = strconv.FormatInt(local.ProjectID, 10)
		}
	}
	if ref == "" {
		return nil, nil, exitf(ExitError, "name the project with --project (no linked checkout here — `fulcrum context --project <name>` links one)")
	}
	project, err := resolveProject(client, ref)
	if err != nil {
		return nil, nil, err
	}
	return client, project, nil
}

// contextDocumentsAfterContext is `fulcrum context`'s second step. The
// estimation context is the command's job and has already been written;
// the documents are a bonus, so a server that predates them (404), or a
// failure fetching them, is reported without failing the run.
func (a *App) contextDocumentsAfterContext(client *api.Client, projectID int64, into string) {
	documents, err := client.ContextDocuments(background(), projectID)
	if err != nil {
		if apiErr, ok := api.AsError(err); ok && apiErr.Status == 404 {
			return
		}
		fmt.Fprintf(a.Stderr, "could not pull the project's context documents: %v\n", wrapAPIError(err))
		return
	}
	if err := a.writeContextDocuments(documents, projectID, into); err != nil {
		fmt.Fprintf(a.Stderr, "could not write the project's context documents: %v\n", err)
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func shortSHA(commit string) string {
	if len(commit) > 10 {
		return commit[:10]
	}
	return commit
}

func humanBytes(n int) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%d B", n)
	}
}
