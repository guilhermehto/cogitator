package agentcli_test

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/guilhermehto/cogitator/internal/agentcli"
)

const (
	commandRouter = "../../cmd/cogitator/main.go"
	cliReference  = "../../docs/reference/cli.md"
)

// runGuide runs `cogitator guide <args>`.
func runGuide(args ...string) outcome {
	var stdout, stderr bytes.Buffer
	cli := agentcli.CLI{Stdout: &stdout, Stderr: &stderr}

	exitCode := cli.Guide(args)
	return outcome{exitCode: exitCode, stdout: stdout.String(), stderr: stderr.String()}
}

func TestGuide_ErrorsListsTheEightExitClasses(t *testing.T) {
	got := runGuide("errors")

	if got.exitCode != 0 || got.stderr != "" {
		t.Fatalf("exit = %d, stderr = %q, want 0 and no line on stderr", got.exitCode, got.stderr)
	}

	classes := []string{"ok", "failed", "usage", "unavailable", "not_found", "ambiguous", "refused", "retry"}
	for exitCode, class := range classes {
		row := fmt.Sprintf("\n| %d    | `%s`", exitCode, class)
		if !strings.Contains(got.stdout, row) {
			t.Errorf("the section errors lacks the row of exit code %d, class %s:\n%s", exitCode, class, got.stdout)
		}
	}
	if !strings.Contains(got.stdout, "run a command again only when `error.retry` is `same_command`") {
		t.Errorf("the section errors lacks the retry rule:\n%s", got.stdout)
	}
}

func TestGuide_PrintsTheFullGuideWithNoSection(t *testing.T) {
	got := runGuide()

	if got.exitCode != 0 || got.stderr != "" {
		t.Fatalf("exit = %d, stderr = %q, want 0 and no line on stderr", got.exitCode, got.stderr)
	}
	rest := got.stdout
	for _, heading := range []string{"# cogitator guide\n", "\n## Rules\n", "\n## Commands\n", "\n## Recall\n", "\n## Standup\n", "\n## Dispatch\n", "\n## Errors\n"} {
		_, after, found := strings.Cut(rest, heading)
		if !found {
			t.Fatalf("the guide lacks the heading %q after the headings before it", heading)
		}
		rest = after
	}
	if !strings.Contains(got.stdout, "prints one section alone: recall, standup, dispatch, errors.\n") {
		t.Errorf("the guide lacks the index of its sections:\n%s", got.stdout)
	}
}

func TestGuide_DispatchTellsWhenToAskAndWhenToRetry(t *testing.T) {
	got := runGuide("dispatch")

	if got.exitCode != 0 || got.stderr != "" || !strings.HasPrefix(got.stdout, "## Dispatch\n") {
		t.Fatalf("exit = %d, stderr = %q, stdout starts with %q, want the section dispatch", got.exitCode, got.stderr, strings.SplitN(got.stdout, "\n", 2)[0])
	}
	for _, word := range []string{"`--dry-run`", "`no_workspace`", "`existing`", "`unconfirmed`", "`same_command`", "`cogitator workspaces create "} {
		if !strings.Contains(got.stdout, word) {
			t.Errorf("the section dispatch lacks %s:\n%s", word, got.stdout)
		}
	}
	if lines := strings.Count(got.stdout, "\n"); lines > 60 {
		t.Errorf("the section dispatch has %d lines, want 60 at most", lines)
	}
	if strings.Contains(strings.ToLower(got.stdout), "beads") {
		t.Errorf("the section dispatch names a tracker:\n%s", got.stdout)
	}
}

// agentCommandWords returns the first words that the command router gives to
// this package: the rows of its table whose function calls agentcli.
func agentCommandWords(t *testing.T) []string {
	t.Helper()

	router, err := parser.ParseFile(token.NewFileSet(), commandRouter, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}

	runsAgentCommand := map[string]bool{}
	var table *ast.FuncDecl
	for _, decl := range router.Decls {
		function, isFunction := decl.(*ast.FuncDecl)
		if !isFunction || function.Recv != nil {
			continue
		}

		runsAgentCommand[function.Name.Name] = selectsFrom(function, "agentcli")
		if function.Name.Name == "subcommands" {
			table = function
		}
	}
	if table == nil {
		t.Fatalf("%s has no function subcommands", commandRouter)
	}

	var words []string
	ast.Inspect(table, func(node ast.Node) bool {
		row, isRow := node.(*ast.CompositeLit)
		if !isRow || len(row.Elts) != 2 {
			return true
		}

		word, hasWord := row.Elts[0].(*ast.BasicLit)
		runner, hasRunner := row.Elts[1].(*ast.Ident)
		if !hasWord || !hasRunner || !runsAgentCommand[runner.Name] {
			return true
		}

		name, err := strconv.Unquote(word.Value)
		if err != nil {
			t.Fatalf("the row %s of subcommands has no word: %v", word.Value, err)
		}
		words = append(words, name)
		return true
	})
	return words
}

// selectsFrom tells whether function names a member of the package pkg.
func selectsFrom(function *ast.FuncDecl, pkg string) bool {
	found := false
	ast.Inspect(function, func(node ast.Node) bool {
		selector, isSelector := node.(*ast.SelectorExpr)
		if !isSelector {
			return !found
		}

		if qualifier, isIdent := selector.X.(*ast.Ident); isIdent && qualifier.Name == pkg {
			found = true
		}
		return !found
	})
	return found
}

func TestGuideAndCLIReference_NameEachCommandWordRoutedForAgents(t *testing.T) {
	words := agentCommandWords(t)
	for _, known := range []string{"sessions", "standup", "jump", "dispatch", "workspaces"} {
		if !slices.Contains(words, known) {
			t.Fatalf("command words routed for agents = %v, want %s among them", words, known)
		}
	}

	guide := runGuide().stdout
	reference, err := os.ReadFile(cliReference)
	if err != nil {
		t.Fatal(err)
	}

	for _, word := range words {
		command := "`cogitator " + word
		if !strings.Contains(guide, command) {
			t.Errorf("the guide lacks %s`", command)
		}
		if !strings.Contains(string(reference), command) {
			t.Errorf("%s lacks %s`", cliReference, command)
		}
	}
}

func TestGuide_PrintsOneSectionAlone(t *testing.T) {
	got := runGuide("standup")

	if got.exitCode != 0 || !strings.HasPrefix(got.stdout, "## Standup\n") {
		t.Errorf("exit = %d, stdout starts with %q, want the section standup", got.exitCode, strings.SplitN(got.stdout, "\n", 2)[0])
	}
	if strings.Contains(got.stdout, "## Recall") || strings.Contains(got.stdout, "## Dispatch") || strings.Contains(got.stdout, "## Errors") {
		t.Errorf("stdout holds another section:\n%s", got.stdout)
	}
}

func TestGuide_PrintsTheSkillStubWithSkill(t *testing.T) {
	got := runGuide("--skill")

	if got.exitCode != 0 || !strings.HasPrefix(got.stdout, "---\nname: cogitator\n") ||
		!strings.HasSuffix(got.stdout, "\nRun `cogitator guide` and follow it.\n") {
		t.Errorf("exit = %d, stdout = %q, want the skill file that sends an agent to the guide", got.exitCode, got.stdout)
	}
}

func TestGuide_RefusesBadArgumentsAsAUsageError(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"section that does not exist", []string{"dispach"}},
		{"two sections", []string{"recall", "errors"}},
		{"skill with a section", []string{"--skill", "recall"}},
		{"flag that does not exist", []string{"--json"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := runGuide(tc.args...)

			if got.exitCode != 2 || got.stdout != "" {
				t.Errorf("exit = %d, stdout = %q, want 2 and no text on stdout", got.exitCode, got.stdout)
			}
			if !strings.Contains(got.stderr, "usage: cogitator guide [recall|standup|dispatch|errors] [--skill]") {
				t.Errorf("stderr = %q, want the usage", got.stderr)
			}
		})
	}
}
