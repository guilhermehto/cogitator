package launch

import (
	"path/filepath"

	"github.com/guilhermehto/cogitator/internal/git"
	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/mux"
	"github.com/guilhermehto/cogitator/internal/pathnorm"
)

// Git creates worktrees. Both methods return the canonical path of the new
// worktree.
type Git interface {
	AddWorktree(repoPath, branch, dest string) (string, error)
	FetchAndAddWorktree(repoPath, branch, dest string) (string, error)
}

// WorktreeRequest describes one worktree to create and launch a harness in.
type WorktreeRequest struct {
	Repo   string
	Branch string
	Dest   string
	// Harness is the harness kind to launch; empty means opencode.
	Harness string
	Mode    mux.LaunchMode
	// FromRemote fetches Branch from origin and checks it out; otherwise a
	// fresh branch is created off the current HEAD.
	FromRemote bool
	// Background is Options.Focus inverted, so the zero value selects the new
	// window as a create from the TUI does.
	Background bool
	// Spec is Options.Spec for the session of the new worktree.
	Spec harness.LaunchSpec
}

// CreateWorktree creates a git worktree for req.Branch under req.Repo, then
// launches the harness in a new window and selects it. Result.Dir is the
// canonical post-create path. A window or select failure returns that path
// together with the error, because the worktree already exists.
//
// With req.Background the window is not selected: no client moves when the
// backend can avoid that, and Result.FocusMoved tells when it could not.
func CreateWorktree(backend mux.Backend, gitOps Git, harnesses Harnesses, req WorktreeRequest) (Result, error) {
	if backend == nil || !backend.Available() {
		return Result{}, mux.ErrNotAvailable
	}

	kind := kindOrOpenCode(req.Harness)
	opts := Options{Mode: req.Mode, Focus: !req.Background, Spec: req.Spec}

	// The harness accepts or refuses a spec whatever the directory is, so a
	// refused spec leaves no worktree behind.
	if _, err := newHarnessCommand(worktreeTarget(req, kind, req.Dest), harnesses, opts); err != nil {
		return Result{}, err
	}

	addWorktree := worktreeAddFn(gitOps, req.FromRemote)
	canonDest, err := addWorktree(req.Repo, req.Branch, req.Dest)
	if err != nil {
		return Result{}, err
	}

	result := Result{Dir: canonDest, HarnessKind: string(kind)}
	target := worktreeTarget(req, kind, canonDest)

	command, err := newHarnessCommand(target, harnesses, opts)
	if err != nil {
		return result, err
	}

	launched, err := command.startInNewWindow(backend, result, target, opts)
	if err != nil {
		return launched, err
	}
	// A launch reports the harness kind of an override only; a create always
	// reports its kind.
	launched.HarnessKind = result.HarnessKind

	if req.Background {
		return withdrawIfSessionReused(backend, result, launched, req.Mode), nil
	}

	return selectWindow(backend, launched, launched.Window, mux.ModeWindow, "")
}

func worktreeTarget(req WorktreeRequest, kind harness.Kind, dir string) Target {
	return Target{
		Dir:                  dir,
		Name:                 filepath.Base(req.Repo) + "/" + req.Branch,
		Harness:              string(kind),
		HarnessAuthoritative: true,
	}
}

// WorktreeDest returns the canonical destination of the worktree for branch
// of repo under root.
func WorktreeDest(root, repo, branch string) (string, error) {
	return pathnorm.Canonical(filepath.Join(root, filepath.Base(repo)+"-"+branch))
}

// worktreeAddFn selects the fetch-then-checkout path when fromRemote is true
// and the create-fresh-branch path otherwise. A nil gitOps falls back to the
// package-level git functions.
func worktreeAddFn(gitOps Git, fromRemote bool) func(repoPath, branch, dest string) (string, error) {
	switch {
	case gitOps != nil && fromRemote:
		return gitOps.FetchAndAddWorktree
	case gitOps != nil:
		return gitOps.AddWorktree
	case fromRemote:
		return git.FetchAndAddWorktree
	default:
		return git.AddWorktree
	}
}
