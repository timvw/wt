package cmd

import (
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/manifoldco/promptui"
	"github.com/spf13/cobra"
	"github.com/timvw/wt/internal/fuzzy"
)

var prCmd = &cobra.Command{
	Use:   "pr [number|url]",
	Short: "Checkout GitHub PR in worktree (uses gh CLI)",
	Long: `Checkout a GitHub Pull Request in a worktree.

Looks up the PR's actual branch name using the 'gh' CLI, then creates
a worktree with that branch name — just like 'wt checkout <branch>'.
For GitLab Merge Requests, use 'wt mr' instead.

Examples:
  wt pr                                        # Interactive PR selection
  wt pr 123                                    # GitHub PR number
  wt pr -r upstream 123                        # PR #123 of the repository behind 'upstream'
  wt pr https://github.com/org/repo/pull/123   # GitHub PR URL`,
	Args: cobra.RangeArgs(0, 1),
	RunE: func(cmd *cobra.Command, args []string) error {
		var input string

		// Interactive selection if no PR provided
		if len(args) == 0 {
			if isJSONOutput() {
				return fmt.Errorf("wt pr with --format json requires an explicit PR number or URL")
			}
			if err := requireRemote(currentRemote()); err != nil {
				return err
			}
			numbers, labels, err := getOpenPRs(forgeRepoArg(currentRemote(), RemoteGitHub))
			if err != nil {
				return fmt.Errorf("failed to get PRs: %w (is 'gh' CLI installed?)", err)
			}
			if len(labels) == 0 {
				return fmt.Errorf("no open PRs found")
			}

			prompt := promptui.Select{
				Label:             "Select Pull Request",
				Items:             labels,
				Searcher:          fuzzy.Searcher(labels),
				StartInSearchMode: true,
				Stdout:            promptOutput(),
			}
			idx, _, err := prompt.Run()
			if err != nil {
				return fmt.Errorf("selection cancelled")
			}
			input = numbers[idx]
		} else {
			input = args[0]
		}

		return checkoutPROrMR(cmd, input, RemoteGitHub)
	},
}

var mrCmd = &cobra.Command{
	Use:   "mr [number|url]",
	Short: "Checkout GitLab MR in worktree (uses glab CLI)",
	Long: `Checkout a GitLab Merge Request in a worktree.

Looks up the MR's actual branch name using the 'glab' CLI, then creates
a worktree with that branch name — just like 'wt checkout <branch>'.
For GitHub Pull Requests, use 'wt pr' instead.

Examples:
  wt mr                                        # Interactive MR selection
  wt mr 123                                    # GitLab MR number
  wt mr -r upstream 123                        # MR !123 of the project behind 'upstream'
  wt mr https://gitlab.com/org/repo/-/merge_requests/123  # GitLab MR URL`,
	Args: cobra.RangeArgs(0, 1),
	RunE: func(cmd *cobra.Command, args []string) error {
		var input string

		// Interactive selection if no MR provided
		if len(args) == 0 {
			if isJSONOutput() {
				return fmt.Errorf("wt mr with --format json requires an explicit MR number or URL")
			}
			if err := requireRemote(currentRemote()); err != nil {
				return err
			}
			numbers, labels, err := getOpenMRs(forgeRepoArg(currentRemote(), RemoteGitLab))
			if err != nil {
				return fmt.Errorf("failed to get MRs: %w (is 'glab' CLI installed?)", err)
			}
			if len(labels) == 0 {
				return fmt.Errorf("no open MRs found")
			}

			prompt := promptui.Select{
				Label:             "Select Merge Request",
				Items:             labels,
				Searcher:          fuzzy.Searcher(labels),
				StartInSearchMode: true,
				Stdout:            promptOutput(),
			}
			idx, _, err := prompt.Run()
			if err != nil {
				return fmt.Errorf("selection cancelled")
			}
			input = numbers[idx]
		} else {
			input = args[0]
		}

		return checkoutPROrMR(cmd, input, RemoteGitLab)
	},
}

func checkoutPROrMR(cmd *cobra.Command, input string, remoteType RemoteType) error {
	jsonMode := isJSONOutput()
	prNumber, err := getPRNumber(input)
	if err != nil {
		return err
	}

	var refSpec, prefix string

	switch remoteType {
	case RemoteGitHub:
		refSpec = fmt.Sprintf("pull/%s/head", prNumber)
		prefix = "pr"
		if _, err := exec.LookPath("gh"); err != nil {
			return fmt.Errorf("'gh' CLI not found. Install it from https://cli.github.com")
		}
	case RemoteGitLab:
		refSpec = fmt.Sprintf("merge-requests/%s/head", prNumber)
		prefix = "mr"
		if _, err := exec.LookPath("glab"); err != nil {
			return fmt.Errorf("'glab' CLI not found. Install it from https://gitlab.com/gitlab-org/cli")
		}
	default:
		return fmt.Errorf("invalid remote type")
	}

	// One remote for the whole operation: the PR/MR is looked up in the
	// repository behind it and its branch fetched from it, so the two cannot
	// disagree about which repository #N belongs to.
	remote := currentRemote()
	if err := requireRemote(remote); err != nil {
		return err
	}

	// Look up the actual branch name from the PR/MR
	branch, err := getPRBranchName(prNumber, remoteType, forgeRepoArg(remote, remoteType))
	if err != nil {
		return fmt.Errorf("failed to look up branch for %s #%s: %w", strings.ToUpper(prefix), prNumber, err)
	}

	info, err := getRepoInfo()
	if err != nil {
		return err
	}

	// Check if worktree already exists for this branch
	if existingPath, exists := worktreeExists(branch); exists {
		// Same reasoning as checkout: `wt pr 123` on a worktree made before
		// [files] existed is how that worktree catches up. On one that already
		// has everything this is a no-op — existing destinations are skipped.
		files := materialiseFiles(info, existingPath, noCopyFiles)

		if jsonMode {
			data := map[string]any{
				"status":      "exists",
				"id":          prNumber,
				"kind":        prefix,
				"branch":      branch,
				"path":        existingPath,
				"navigate_to": existingPath,
			}
			if files != nil {
				data["files"] = files
			}
			return emitJSONSuccess(cmd, data)
		}
		fmt.Printf("✓ Worktree already exists: %s\n", existingPath)
		printCDMarker(existingPath)
		return nil
	}

	path, err := buildWorktreePath(info, branch)
	if err != nil {
		return err
	}

	// Determine hook name based on remote type
	hookPrefix := "pr"
	if remoteType == RemoteGitLab {
		hookPrefix = "mr"
	}
	hookEnv := buildHookEnv(info, branch, path)

	// Run pre-pr/pre-mr hooks
	preHookName := "pre_" + hookPrefix
	if err := runHooks(preHookName, getHooks(preHookName), hookEnv); err != nil {
		return fmt.Errorf("%s hook failed: %w", preHookName, err)
	}

	startPoint, track := fetchRequestHead(remote, refSpec, branch)

	// Create worktree — an existing local branch as is, otherwise a new one
	// from what fetchRequestHead resolved.
	var gitCmd *exec.Cmd
	switch {
	case localBranchExists(branch):
		gitCmd = exec.Command("git", "worktree", "add", path, branch)
	case startPoint != "":
		gitCmd = exec.Command("git", "worktree", "add", path, "-b", branch, startPoint)
	default:
		return fmt.Errorf("could not fetch %s #%s from remote %q (tried %s and branch %s)", strings.ToUpper(prefix), prNumber, remote, refSpec, branch)
	}
	if !jsonMode {
		gitCmd.Stdout = os.Stdout
		gitCmd.Stderr = os.Stderr
	}
	if err := gitCmd.Run(); err != nil {
		return fmt.Errorf("failed to create worktree: %w", err)
	}

	// Track the remote branch only when it is the request's head (see
	// fetchRequestHead); a fork's branch has nothing on this remote to track.
	if track {
		upstreamCmd := exec.Command("git", "branch", "--set-upstream-to",
			fmt.Sprintf("%s/%s", remote, branch), branch)
		_ = upstreamCmd.Run()
	}

	if !jsonMode {
		fmt.Printf("✓ %s #%s (%s) checked out at: %s\n", strings.ToUpper(prefix), prNumber, branch, path)
	}

	// Materialise [files] before post_pr/post_mr hooks — see create.go.
	files := materialiseFiles(info, path, noCopyFiles)

	// Run post-pr/post-mr hooks (warn only)
	postHookName := "post_" + hookPrefix
	_ = runHooks(postHookName, getHooks(postHookName), hookEnv)

	if jsonMode {
		data := map[string]any{
			"status":      "created",
			"id":          prNumber,
			"kind":        prefix,
			"branch":      branch,
			"path":        path,
			"navigate_to": path,
		}
		if files != nil {
			data["files"] = files
		}
		return emitJSONSuccess(cmd, data)
	}

	printCDMarker(path)
	return nil
}

// fetchRequestHead fetches a PR/MR from the remote and returns the revision to
// start its worktree branch from, and whether that branch can track
// <remote>/<branch>.
//
// The request's own head ref (pull/N/head, merge-requests/N/head) is what
// identifies its code. The branch of the same name on the remote is only the
// same thing when the request comes from that repository: a PR from a fork
// whose branch is called "main" — or anything else the base repository also
// has — would otherwise be checked out as the base repository's branch. So the
// head ref is fetched first, and the same-name branch is used (and tracked)
// only when it points at that very commit.
//
// When the head ref cannot be fetched (a forge or mirror without those refs),
// the same-name branch is all there is, and is used as before.
func fetchRequestHead(remote, refSpec, branch string) (startPoint string, track bool) {
	headSHA := ""
	headFetch := exec.Command("git", "fetch", remote, refSpec)
	headFetch.Stderr = os.Stderr
	if headFetch.Run() == nil {
		if out, err := exec.Command("git", "rev-parse", "--verify", "FETCH_HEAD^{commit}").Output(); err == nil {
			headSHA = strings.TrimSpace(string(out))
		}
	}

	remoteRef := "refs/remotes/" + remote + "/" + branch
	branchFetch := exec.Command("git", "fetch", remote, branch)
	branchFetch.Stderr = os.Stderr
	if branchFetch.Run() == nil {
		if out, err := exec.Command("git", "rev-parse", "--verify", "--quiet", remoteRef+"^{commit}").Output(); err == nil {
			if sha := strings.TrimSpace(string(out)); headSHA == "" || sha == headSHA {
				return remoteRef, true
			}
		}
	}

	if headSHA == "" {
		return "", false
	}
	// A request from a fork. If its local branch already exists from an
	// earlier checkout, bring it up to date the way wt always has; git refuses
	// anything but a fast-forward, and refuses a branch checked out somewhere.
	if localBranchExists(branch) {
		update := exec.Command("git", "fetch", remote, fmt.Sprintf("%s:%s", refSpec, branch))
		update.Stderr = os.Stderr
		_ = update.Run()
	}
	return headSHA, false
}
