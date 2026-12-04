// Package agentcli holds the commands that an agent calls. Each command
// prints one JSON document on stdout, for success and for an error, and its
// exit code is the class of the outcome. No command starts the TUI or asks
// for input. The package must not import bubbletea or internal/ui.
package agentcli

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"slices"
	"time"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/agents"
	"github.com/guilhermehto/cogitator/internal/records"
	"github.com/guilhermehto/cogitator/internal/settings"
)

// Feed is the part of the feed client that the commands use. The TUI process
// is the only writer of cogitator state, so a write command asks the TUI
// through Do or DoFor and changes nothing itself.
type Feed interface {
	List(ctx context.Context) ([]agents.Agent, error)
	Probe(ctx context.Context) agentfeed.DialState
	Do(ctx context.Context, op string, args json.RawMessage, wait time.Duration) (json.RawMessage, error)
	// DoFor is Do for an operation that moves the multiplexer client
	// terminalClient.
	DoFor(ctx context.Context, terminalClient, op string, args json.RawMessage, wait time.Duration) (json.RawMessage, error)
	SocketPath() string
}

// CLI runs the agent-facing commands on its seams.
type CLI struct {
	Feed Feed
	// OpenRecords gives the reader of the record files.
	OpenRecords func() (records.Reader, error)
	Stdout      io.Writer
	Stderr      io.Writer
	Now         func() time.Time
	// CurrentClient names the multiplexer client that runs the command, and
	// "" when the multiplexer gives none. This package cannot ask the
	// multiplexer, so New leaves it nil, and nil gives no client.
	CurrentClient func() string
}

// New returns a CLI on the feed socket of the running TUI and the record
// files of the state directory.
func New(stdout, stderr io.Writer) CLI {
	return CLI{
		Feed:        agentfeed.NewClient(),
		OpenRecords: openStateRecords,
		Stdout:      stdout,
		Stderr:      stderr,
		Now:         time.Now,
	}
}

func openStateRecords() (records.Reader, error) {
	stateDir, err := settings.StateDir()
	if err != nil {
		return nil, err
	}
	return records.Open(records.Dir(stateDir)), nil
}

// runFunc runs a verb with the words that follow it on the command line.
type runFunc func(ctx context.Context, operands []string) (reply any, failed *failure)

// verb is one action of a command word. bind registers the flags of the verb
// and returns the function that runs it with their values.
type verb struct {
	name string
	bind func(flags *flag.FlagSet) runFunc
}

// runVerb runs the verb that args name. The verb word and the flags can come
// in any order, so the flags of all verbs find the verb word first, and the
// flags of that verb alone then read the command line.
func runVerb(ctx context.Context, verbs []verb, usage string, args []string) (any, *failure) {
	words, err := parseArgs(flagsOfAll(verbs), args)
	if err != nil {
		return nil, badArgs(err.Error(), usage)
	}
	if len(words) == 0 {
		return nil, badArgs("the command needs a verb", usage)
	}

	chosen := slices.IndexFunc(verbs, func(v verb) bool { return v.name == words[0] })
	if chosen < 0 {
		return nil, badArgs("unknown verb "+words[0], usage)
	}

	flags := newFlagSet()
	run := verbs[chosen].bind(flags)
	words, err = parseArgs(flags, args)
	if err != nil {
		return nil, badArgs(err.Error(), usage)
	}
	return run(ctx, words[1:])
}

func badArgs(message, usage string) *failure {
	return fail(codeBadArgs, message).withHint(usage)
}

func newFlagSet() *flag.FlagSet {
	flags := flag.NewFlagSet("", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	return flags
}

func flagsOfAll(verbs []verb) *flag.FlagSet {
	all := newFlagSet()
	for _, v := range verbs {
		own := newFlagSet()
		v.bind(own)
		own.VisitAll(func(f *flag.Flag) {
			if all.Lookup(f.Name) == nil {
				all.Var(f.Value, f.Name, f.Usage)
			}
		})
	}
	return all
}

// parseArgs reads args with flags and returns the words that are not flags.
// Flags can come before, between and after those words. Each word after a
// "--" is not a flag.
func parseArgs(flags *flag.FlagSet, args []string) (words []string, err error) {
	rest := args
	var afterTerminator []string
	if terminator := slices.Index(args, "--"); terminator >= 0 {
		rest, afterTerminator = args[:terminator], args[terminator+1:]
	}

	for len(rest) > 0 {
		if err := flags.Parse(rest); err != nil {
			return nil, err
		}

		rest = flags.Args()
		if len(rest) > 0 {
			words = append(words, rest[0])
			rest = rest[1:]
		}
	}
	return append(words, afterTerminator...), nil
}
