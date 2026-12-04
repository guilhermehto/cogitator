package launch

import (
	"path/filepath"

	"github.com/guilhermehto/cogitator/internal/git"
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
}

// CreateWorktree creates a git worktree for req.Branch under req.Repo, then
// launches the harness in a new window and selects it. Result.Dir is the
// canonical post-create path. A window or select failure returns that path
// together with the error, because the worktree already exists.
func CreateWorktree(backend mux.Backend, gitOps Git, harnesses Harnesses, req WorktreeRequest) (Result, error) {
	if backend == nil || !backend.Available() {
		return Result{}, mux.ErrNotAvailable
	}

	addWorktree := worktreeAddFn(gitOps, req.FromRemote)
	canonDest, err := addWorktree(req.Repo, req.Branch, req.Dest)
	if err != nil {
		return Result{}, err
	}

	kind := kindOrOpenCode(req.Harness)
	result := Result{Dir: canonDest, HarnessKind: string(kind)}
	argv := harnessArgv(harnesses, kind, canonDest, "")
	windowName := filepath.Base(req.Repo) + "/" + req.Branch

	window, err := backend.EnsureWindow(canonDest, windowName, argv, req.Mode)
	if err != nil {
		return result, err
	}
	result.Launched = true

	return selectWindow(backend, result, window, mux.ModeWindow, "")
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
