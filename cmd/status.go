package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/timvw/wt/internal/color"
)

type worktreeStatus struct {
	Path        string `json:"path"`
	Branch      string `json:"branch"`
	HEAD        string `json:"head,omitempty"`
	Dirty       bool   `json:"dirty"`
	Ahead       int    `json:"ahead"`
	Behind      int    `json:"behind"`
	Current     bool   `json:"current"`
	HasUpstream bool   `json:"has_upstream"`
	CI          string `json:"ci,omitempty"`
}

var statusCI bool

var statusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show status dashboard of all worktrees",
	Long: `Show a dashboard of all worktrees with their status.

For each worktree, shows: path, branch, dirty/clean state, and
ahead/behind counts relative to upstream.

Use --ci to include CI/CD pipeline status for each branch
(requires gh CLI for GitHub or glab CLI for GitLab).

Use --format json for machine-readable output.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		entries, err := getWorktreeListPorcelain()
		if err != nil {
			return fmt.Errorf("failed to list worktrees: %w", err)
		}

		cwd, err := os.Getwd()
		if err != nil {
			cwd = ""
		}

		var statuses []worktreeStatus
		for _, e := range entries {
			st := worktreeStatus{
				Path:    e.Path,
				Branch:  e.Branch,
				HEAD:    e.HEAD,
				Current: e.Path == cwd,
			}

			// Determine dirty state
			porcelainOut, gitErr := gitStatusPorcelain(e.Path)
			if gitErr == nil {
				st.Dirty = isDirtyStatus(porcelainOut)
			}

			// Determine ahead/behind
			revListOut, revErr := gitRevListAheadBehind(e.Path)
			if revErr == nil {
				ahead, behind, parseErr := parseAheadBehind(revListOut)
				if parseErr == nil {
					st.Ahead = ahead
					st.Behind = behind
					st.HasUpstream = true
				}
			}

			statuses = append(statuses, st)
		}

		// Fetch CI status if requested
		if statusCI {
			ciStatuses := getCIStatuses(statuses)
			for i, ci := range ciStatuses {
				statuses[i].CI = ci
			}
		}

		if isJSONOutput() {
			return emitJSONSuccess(cmd, map[string]any{"worktrees": statuses})
		}

		useColor := color.IsEnabled()
		for _, st := range statuses {
			fmt.Println(formatStatusLineColor(st, useColor))
		}
		return nil
	},
}

// parseAheadBehind parses the output of git rev-list --left-right --count HEAD...@{upstream}.
// The output format is "ahead\tbehind\n".
func parseAheadBehind(output string) (int, int, error) {
	trimmed := strings.TrimSpace(output)
	if trimmed == "" {
		return 0, 0, fmt.Errorf("empty rev-list output")
	}

	parts := strings.Split(trimmed, "\t")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("unexpected rev-list format: %q", trimmed)
	}

	ahead, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, fmt.Errorf("invalid ahead count %q: %w", parts[0], err)
	}

	behind, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, 0, fmt.Errorf("invalid behind count %q: %w", parts[1], err)
	}

	return ahead, behind, nil
}

// isDirtyStatus returns true if the porcelain output indicates uncommitted changes.
func isDirtyStatus(porcelainOutput string) bool {
	return strings.TrimSpace(porcelainOutput) != ""
}

// formatStatusLine formats a single worktree status entry as a human-readable line (no color).
func formatStatusLine(st worktreeStatus) string {
	return formatStatusLineColor(st, false)
}

// formatStatusLineColor formats a single worktree status entry as a human-readable line.
// When color is true, ANSI escape codes are added for visual distinction.
func formatStatusLineColor(st worktreeStatus, useColor bool) string {
	marker := " "
	if st.Current {
		marker = "*"
	}

	state := "clean"
	if st.Dirty {
		state = "dirty"
	}

	tracking := fmt.Sprintf("↑%d ↓%d", st.Ahead, st.Behind)
	if !st.HasUpstream {
		tracking = "no upstream"
	}

	ci := ""
	if st.CI != "" {
		ci = " " + st.CI
	}

	if !useColor {
		return fmt.Sprintf("%s %-14s %-30s %-7s %s%s", marker, st.Branch, st.Path, state, tracking, ci)
	}

	// Apply colors
	if st.Current {
		marker = color.Colorize("*", color.Bold+";"+color.CyanRaw)
	}

	branch := color.Colorize(st.Branch, color.Bold)

	if st.Dirty {
		state = color.Colorize("dirty", color.Red)
	} else {
		state = color.Colorize("clean", color.Green)
	}

	if !st.HasUpstream {
		tracking = color.Colorize("no upstream", color.Dim)
	} else {
		aheadStr := fmt.Sprintf("↑%d", st.Ahead)
		behindStr := fmt.Sprintf("↓%d", st.Behind)
		if st.Ahead > 0 {
			aheadStr = color.Colorize(aheadStr, color.Yellow)
		}
		if st.Behind > 0 {
			behindStr = color.Colorize(behindStr, color.Yellow)
		}
		tracking = aheadStr + " " + behindStr
	}

	if st.CI != "" {
		ci = " " + formatCIColor(st.CI)
	}

	return fmt.Sprintf("%s %-14s %-30s %-7s %s%s", marker, branch, st.Path, state, tracking, ci)
}

// formatCIColor applies color to a CI status string.
func formatCIColor(ci string) string {
	switch ci {
	case "pass":
		return color.Colorize("✓ CI", color.Green)
	case "fail":
		return color.Colorize("✗ CI", color.Red)
	case "pending":
		return color.Colorize("● CI", color.Yellow)
	default:
		return color.Colorize(ci, color.Dim)
	}
}

// gitStatusPorcelain runs git status --porcelain in the given directory.
func gitStatusPorcelain(dir string) (string, error) {
	cmd := exec.Command("git", "-C", dir, "status", "--porcelain")
	output, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return string(output), nil
}

// gitRevListAheadBehind runs git rev-list --left-right --count HEAD...@{upstream} in the given directory.
func gitRevListAheadBehind(dir string) (string, error) {
	cmd := exec.Command("git", "-C", dir, "rev-list", "--left-right", "--count", "HEAD...@{upstream}")
	output, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return string(output), nil
}

// getCIStatuses fetches CI check status for each worktree branch.
// Returns a slice parallel to statuses.
//
// Each branch is looked up on the remote it tracks (see branchUpstream) — in a
// fork workflow that is your fork, where the branch was pushed and its CI ran —
// under the branch name it has there. The forge, and so the CLI, is decided per
// remote, so a repository with a GitHub and a GitLab remote asks each the right
// way.
func getCIStatuses(statuses []worktreeStatus) []string {
	results := make([]string, len(statuses))

	type remoteForge struct {
		forge forgeRemote
		typ   RemoteType
	}
	forges := map[string]remoteForge{}
	forgeFor := func(remote string) remoteForge {
		if f, ok := forges[remote]; ok {
			return f
		}
		f := remoteForge{typ: RemoteUnknown}
		if fr, ok := resolveForgeRemote(remote); ok {
			f = remoteForge{forge: fr, typ: detectCIRemoteType(fr)}
		}
		forges[remote] = f
		return f
	}

	for i, st := range statuses {
		if st.Branch == "" {
			continue
		}
		remote, remoteBranch := branchUpstream(st.Branch)
		f := forgeFor(remote)
		results[i] = fetchCIStatus(remoteBranch, f.forge, f.typ)
	}
	return results
}

// detectCIRemoteType checks whether a remote points to GitHub or GitLab and
// the matching CLI is available.
func detectCIRemoteType(fr forgeRemote) RemoteType {
	if strings.Contains(fr.Host, "github") {
		if _, err := exec.LookPath("gh"); err == nil {
			return RemoteGitHub
		}
	}
	if strings.Contains(fr.Host, "gitlab") {
		if _, err := exec.LookPath("glab"); err == nil {
			return RemoteGitLab
		}
	}
	return RemoteUnknown
}

// fetchCIStatus returns the CI status for a branch of the given repository.
// Returns "pass", "fail", "pending", or "" if unavailable.
func fetchCIStatus(branch string, fr forgeRemote, remoteType RemoteType) string {
	switch remoteType {
	case RemoteGitHub:
		return fetchGitHubCIStatus(branch, fr.repoInfo)
	case RemoteGitLab:
		return fetchGitLabCIStatus(branch, forgeRepoArgFromRemote(fr, RemoteGitLab))
	default:
		return ""
	}
}

// fetchGitHubCIStatus uses gh to get CI status for a branch.
// Checks both the commit status API and the check runs API (GitHub Actions),
// preferring check runs when the commit status API has no results.
func fetchGitHubCIStatus(branch string, repo repoInfo) string {
	// Try check runs first (GitHub Actions uses this)
	checkResult := fetchGitHubCheckRuns(branch, repo)
	if checkResult != "" {
		return checkResult
	}

	// Fall back to commit status API (older CI integrations)
	cmd := exec.Command("gh", ghAPIArgs(repo, fmt.Sprintf("commits/%s/status", branch),
		"--jq", ".state")...)
	output, err := cmd.Output()
	if err != nil {
		return ""
	}
	return normalizeGitHubState(strings.TrimSpace(string(output)))
}

// fetchGitHubCheckRuns uses gh to get check run conclusions for a branch.
func fetchGitHubCheckRuns(branch string, repo repoInfo) string {
	cmd := exec.Command("gh", ghAPIArgs(repo, fmt.Sprintf("commits/%s/check-runs", branch),
		"--jq", ".check_runs | map(.conclusion) | unique | join(\",\")")...)
	output, err := cmd.Output()
	if err != nil {
		return ""
	}
	return normalizeGitHubCheckRuns(strings.TrimSpace(string(output)))
}

// normalizeGitHubState maps the GitHub combined status API state to our status.
func normalizeGitHubState(state string) string {
	switch state {
	case "success":
		return "pass"
	case "failure", "error":
		return "fail"
	case "pending":
		return "pending"
	default:
		return ""
	}
}

// normalizeGitHubCheckRuns maps GitHub check run conclusions to our status.
// Returns "" when there are no check runs at all.
func normalizeGitHubCheckRuns(conclusions string) string {
	if conclusions == "" {
		return ""
	}
	for _, c := range strings.Split(conclusions, ",") {
		switch c {
		case "failure", "timed_out", "cancelled", "action_required":
			return "fail"
		case "null", "":
			return "pending"
		}
	}
	return "pass"
}

// fetchGitLabCIStatus uses glab to get the pipeline status for a branch.
func fetchGitLabCIStatus(branch string, repo string) string {
	cmd := exec.Command("glab", withRepoArg([]string{"ci", "status", "--branch", branch, "--output", "json"}, repo)...)
	output, err := cmd.Output()
	if err != nil {
		return ""
	}
	return normalizeGitLabState(strings.TrimSpace(string(output)))
}

// normalizeGitLabState maps glab ci status JSON output to our status.
func normalizeGitLabState(jsonOutput string) string {
	// glab ci status --output json returns {"status":"success",...}
	var result struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal([]byte(jsonOutput), &result); err != nil {
		return ""
	}
	switch result.Status {
	case "success":
		return "pass"
	case "failed":
		return "fail"
	case "running", "pending", "created", "waiting_for_resource", "preparing":
		return "pending"
	case "canceled", "skipped":
		return ""
	default:
		return ""
	}
}

// ghAPIArgs builds `gh api` arguments for a repos/<owner>/<repo>/<path>
// endpoint. With a known repository the path and host are spelled out; without
// one, gh's {owner}/{repo} placeholders let it resolve the repository itself.
func ghAPIArgs(repo repoInfo, path string, extra ...string) []string {
	args := []string{"api"}
	if repo.Owner != "" && repo.Name != "" {
		if repo.Host != "" {
			args = append(args, "--hostname", repo.Host)
		}
		args = append(args, fmt.Sprintf("repos/%s/%s/%s", repo.Owner, repo.Name, path))
	} else {
		args = append(args, "repos/{owner}/{repo}/"+path)
	}
	return append(args, extra...)
}
