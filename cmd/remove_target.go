package cmd

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
)

// minDetachedSHAPrefix is the shortest commit prefix accepted when selecting a
// detached worktree by its HEAD.
const minDetachedSHAPrefix = 7

// removeTarget is a worktree selected for removal. Branch is empty for a
// worktree with a detached HEAD. ByBranch records whether it was selected by
// branch name, as opposed to by path, directory name or commit.
type removeTarget struct {
	Path     string
	Branch   string
	HEAD     string
	Detached bool
	ByBranch bool
}

func targetFromEntry(e worktreeListEntry, byBranch bool) removeTarget {
	return removeTarget{Path: e.Path, Branch: e.Branch, HEAD: e.HEAD, Detached: e.Detached, ByBranch: byBranch}
}

// describe returns a one-line description of the target, e.g.
// "/wt/repo/foo (detached HEAD abc1234)" or "/wt/repo/bar (branch bar)".
func (t removeTarget) describe() string {
	if t.Detached || t.Branch == "" {
		return fmt.Sprintf("%s (detached HEAD %s)", t.Path, shortSHA(t.HEAD))
	}
	return fmt.Sprintf("%s (branch %s)", t.Path, t.Branch)
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// findWorktreeForRemoval resolves the argument of `wt remove` to a worktree.
// Branch names are tried first, exactly as before. After that any linked
// worktree can be selected by its path. Worktrees with a detached HEAD, which
// have no branch to name them by, can additionally be selected by directory
// name or by a commit prefix of at least minDetachedSHAPrefix characters.
// The main worktree (entries[0]) is never selected by the fallbacks.
func findWorktreeForRemoval(entries []worktreeListEntry, arg string, caseInsensitive bool) (removeTarget, error) {
	if path, ok := findWorktreeByBranch(entries, arg, caseInsensitive); ok {
		for _, e := range entries {
			if e.Path == path {
				return targetFromEntry(e, true), nil
			}
		}
		return removeTarget{Path: path, Branch: arg, ByBranch: true}, nil
	}

	notFound := fmt.Errorf("no worktree found for branch, path, directory or commit: %s", arg)
	if arg == "" || len(entries) < 2 {
		return removeTarget{}, notFound
	}
	linked := entries[1:]

	// Exact path (absolute, or relative to the current directory).
	if abs, err := filepath.Abs(arg); err == nil {
		want := canonicalPath(abs)
		for _, e := range linked {
			if canonicalPath(e.Path) == want {
				return targetFromEntry(e, false), nil
			}
		}
	}

	var detached []worktreeListEntry
	for _, e := range linked {
		if e.Detached {
			detached = append(detached, e)
		}
	}

	pick := func(match func(worktreeListEntry) bool, what string) (removeTarget, bool, error) {
		var found []worktreeListEntry
		for _, e := range detached {
			if match(e) {
				found = append(found, e)
			}
		}
		switch len(found) {
		case 0:
			return removeTarget{}, false, nil
		case 1:
			return targetFromEntry(found[0], false), true, nil
		default:
			paths := make([]string, len(found))
			for i, e := range found {
				paths[i] = e.Path
			}
			return removeTarget{}, false, fmt.Errorf("%s %q matches multiple detached worktrees: %s", what, arg, strings.Join(paths, ", "))
		}
	}

	if t, ok, err := pick(func(e worktreeListEntry) bool { return filepath.Base(e.Path) == arg }, "directory name"); ok || err != nil {
		return t, err
	}
	if len(arg) >= minDetachedSHAPrefix {
		lower := strings.ToLower(arg)
		if t, ok, err := pick(func(e worktreeListEntry) bool {
			return e.HEAD != "" && strings.HasPrefix(e.HEAD, lower)
		}, "commit"); ok || err != nil {
			return t, err
		}
	}

	return removeTarget{}, notFound
}

// removeSelectionItems lists the linked worktrees offered by the interactive
// `wt remove` picker: the branch name, or for a detached HEAD the directory
// name with its short commit. targets[i] is the worktree behind labels[i].
func removeSelectionItems(entries []worktreeListEntry) (labels []string, targets []removeTarget) {
	if len(entries) < 2 {
		return nil, nil
	}
	for _, e := range entries[1:] {
		if e.Bare {
			continue
		}
		label := e.Branch
		if label == "" {
			label = fmt.Sprintf("%s (detached HEAD %s)", filepath.Base(e.Path), shortSHA(e.HEAD))
		}
		labels = append(labels, label)
		targets = append(targets, targetFromEntry(e, e.Branch != ""))
	}
	return labels, targets
}

// unreachableCommits lists, as "<short sha> <subject>" lines, the commits
// reachable from head but not from any branch, tag or remote-tracking ref.
// These are lost (short of the reflog) once a detached worktree is removed.
func unreachableCommits(head string) ([]string, error) {
	out, err := exec.Command("git", "log", "--format=%h %s", head, "--not", "--branches", "--tags", "--remotes").Output()
	if err != nil {
		return nil, fmt.Errorf("failed to check for unreferenced commits at %s: %w", shortSHA(head), err)
	}
	var commits []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line != "" {
			commits = append(commits, line)
		}
	}
	return commits, nil
}

// checkDetachedCommitsSafe refuses to remove a detached worktree whose HEAD
// carries commits no ref points at, unless force is set.
func checkDetachedCommitsSafe(t removeTarget, force bool) error {
	if force || !t.Detached || t.HEAD == "" {
		return nil
	}
	commits, err := unreachableCommits(t.HEAD)
	if err != nil {
		return err
	}
	if len(commits) == 0 {
		return nil
	}
	return fmt.Errorf("refusing to remove %s: it has %d commit(s) not on any branch, tag or remote:\n  %s\nTo keep them, create a branch first:\n  git branch <name> %s\nor rerun with --force to remove anyway",
		t.describe(), len(commits), strings.Join(commits, "\n  "), shortSHA(t.HEAD))
}
