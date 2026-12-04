package agentcli

import (
	"context"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/control"
)

const dispatchUsage = "usage: cogitator dispatch --name NAME (--repo R ... | --workspace W [--repo R ...]) " +
	"[--branch B] [--harness K] [--prompt TEXT | --prompt-file PATH|-] " +
	"[--task TRACKER:ID] [--task-title T] [--task-url U] [--purpose TEXT] [--key KEY] [--dry-run] [--wait DUR]"

const (
	defaultDispatchWait = 60 * time.Second
	// maxDispatchWait stays below the 2 minutes that an agent gives one tool
	// call, so the command answers before its caller gives up.
	maxDispatchWait = 110 * time.Second
	minDispatchWait = time.Second

	promptFromStdin = "-"
)

type dispatchReply struct {
	okHeader
	Receipt control.Receipt `json:"receipt"`
}

// wordList is a flag that can come more than one time.
type wordList []string

func (l *wordList) String() string {
	return strings.Join(*l, " ")
}

func (l *wordList) Set(word string) error {
	*l = append(*l, word)
	return nil
}

type dispatchFlags struct {
	repos      wordList
	name       *string
	workspace  *string
	branch     *string
	harness    *string
	prompt     *string
	promptFile *string
	task       taskFlags
	purpose    *string
	key        *string
	dryRun     *bool
	wait       *time.Duration
}

func bindDispatch(flags *flag.FlagSet) *dispatchFlags {
	given := &dispatchFlags{
		name:       flags.String("name", "", "the name of the session"),
		workspace:  flags.String("workspace", "", "the workspace that gets the session"),
		branch:     flags.String("branch", "", "the branch of the worktree (default: the name)"),
		harness:    flags.String("harness", "", "the harness kind (default: the configured default)"),
		prompt:     flags.String("prompt", "", "the first prompt"),
		promptFile: flags.String("prompt-file", "", "a file that holds the first prompt; - is stdin"),
		task:       bindTask(flags),
		purpose:    flags.String("purpose", "", "what the session is for"),
		key:        flags.String("key", "", "a key that tells this request from another one"),
		dryRun:     flags.Bool("dry-run", false, "plan the dispatch and change nothing"),
		wait:       flags.Duration("wait", defaultDispatchWait, "how long the command waits for the receipt"),
	}
	flags.Var(&given.repos, "repo", "a repository: an absolute path, a relative path or an exact base name")
	return given
}

// Dispatch runs `cogitator dispatch` and returns the exit code. stdin gives
// the first prompt of `--prompt-file -`.
func (c CLI) Dispatch(ctx context.Context, stdin io.Reader, args []string) int {
	reply, failed := c.dispatch(ctx, stdin, args)
	return respond(c.Stdout, c.Stderr, reply, failed)
}

func (c CLI) dispatch(ctx context.Context, stdin io.Reader, args []string) (any, *failure) {
	flags := newFlagSet()
	given := bindDispatch(flags)

	words, err := parseArgs(flags, args)
	if err != nil {
		return nil, badArgs(err.Error(), dispatchUsage)
	}
	if len(words) != 0 {
		return nil, badArgs("dispatch takes options only", dispatchUsage)
	}

	request, failed := given.args(stdin)
	if failed != nil {
		return nil, failed
	}

	var dispatched control.DispatchResult
	if failed := c.write(ctx, control.OpDispatch, request, *given.wait, &dispatched); failed != nil {
		return nil, failed
	}
	return dispatchReply{okHeader: ok(agentfeed.Running), Receipt: dispatched.Receipt}, nil
}

// args returns the request that the flags name. It checks what the command
// line alone can tell, so a wrong command fails also with the TUI closed.
func (given *dispatchFlags) args(stdin io.Reader) (control.DispatchArgs, *failure) {
	args := control.DispatchArgs{
		Name:      *given.name,
		Workspace: *given.workspace,
		Branch:    *given.branch,
		Harness:   *given.harness,
		Purpose:   *given.purpose,
		Key:       *given.key,
		DryRun:    *given.dryRun,
	}

	if len(given.repos) == 0 && args.Workspace == "" {
		return args, badArgs("a dispatch needs --repo or --workspace", dispatchUsage)
	}
	if *given.wait < minDispatchWait || *given.wait > maxDispatchWait {
		return args, badArgs("--wait takes 1s to 110s", dispatchUsage)
	}

	var failed *failure
	if args.Repos, failed = absoluteRepos(given.repos); failed != nil {
		return args, failed
	}
	if args.Task, failed = given.task.parse(dispatchUsage); failed != nil {
		return args, failed
	}
	if args.Prompt, failed = firstPrompt(*given.prompt, *given.promptFile, stdin); failed != nil {
		return args, failed
	}

	if refused := args.Validate(); refused != nil {
		return args, failureOf(refused).withHint(dispatchUsage)
	}
	return args, nil
}

// absoluteRepos makes each word that is a relative path absolute: the TUI
// has another working directory. A word with no path separator stays as it
// is: it is the base name of a configured repository.
func absoluteRepos(words []string) ([]string, *failure) {
	repos := make([]string, 0, len(words))
	for _, word := range words {
		isPath := strings.ContainsRune(word, filepath.Separator) || word == "." || word == ".."
		if !isPath {
			repos = append(repos, word)
			continue
		}

		absolute, err := filepath.Abs(word)
		if err != nil {
			return nil, badArgs("cannot make the path of --repo absolute", dispatchUsage)
		}
		repos = append(repos, absolute)
	}
	return repos, nil
}

// firstPrompt returns the text of --prompt, else the content of the file of
// --prompt-file. No failure holds text of the prompt. The caller refuses a
// prompt that is too large.
func firstPrompt(text, file string, stdin io.Reader) (string, *failure) {
	switch {
	case text != "" && file != "":
		return "", badArgs("--prompt and --prompt-file cannot go together", dispatchUsage)
	case file == "":
		return text, nil
	}

	content, err := readPrompt(file, stdin)
	switch {
	case err != nil:
		return "", badArgs("cannot read the file of --prompt-file", dispatchUsage)
	case len(content) == 0:
		// A session that starts with no prompt looks like a delivered dispatch.
		return "", badArgs("the file of --prompt-file is empty", dispatchUsage)
	}
	return string(content), nil
}

// readPrompt reads one byte more than a prompt can have, so a prompt that is
// too large is seen and a large file is not read to its end.
func readPrompt(file string, stdin io.Reader) ([]byte, error) {
	source := stdin
	if file != promptFromStdin {
		opened, err := os.Open(file)
		if err != nil {
			return nil, err
		}
		defer opened.Close()

		source = opened
	}
	return io.ReadAll(io.LimitReader(source, control.MaxPromptBytes+1))
}
