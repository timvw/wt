package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

type repoInfo struct {
	Main  string
	Host  string
	Owner string
	Name  string
}

// getDefaultBase returns the default base for new branches: the default
// branch of the configured remote.
//
// refs/remotes/<remote>/HEAD is only created by `git clone` (or `git remote
// set-head`), so a remote added afterwards — the usual way an "upstream" comes
// to exist — has none. origin's is tried next: a fork's default branch almost
// always matches its parent's.
//
// The short name is returned when a local branch of that name exists, which is
// the common case and what `wt create` has always used. Otherwise it is the
// qualified "<remote>/<branch>", so `git worktree add -b x <path> <base>` and
// `git branch --merged <base>` still get a revision they can resolve — upstream
// defaulting to "develop" does not mean you have a local develop.
func getDefaultBase() string {
	remotes := []string{currentRemote()}
	if remotes[0] != defaultRemote {
		remotes = append(remotes, defaultRemote)
	}
	for _, remote := range remotes {
		if name, ok := remoteDefaultBranch(remote); ok {
			if localBranchExists(name) {
				return name
			}
			return remote + "/" + name
		}
	}
	return "main"
}

// remoteDefaultBranch returns the branch refs/remotes/<remote>/HEAD points at.
func remoteDefaultBranch(remote string) (string, bool) {
	prefix := "refs/remotes/" + remote + "/"
	output, err := exec.Command("git", "symbolic-ref", prefix+"HEAD").Output()
	if err != nil {
		return "", false
	}
	ref := strings.TrimSpace(string(output))
	if !strings.HasPrefix(ref, prefix) {
		return "", false
	}
	return strings.TrimPrefix(ref, prefix), true
}

// mainWorktreeBranch is the branch used to recognise the main worktree: origin's
// default branch, "main" without one.
//
// Deliberately independent of the configured remote. The main worktree is
// wherever your primary checkout is, and {.repo.Main} and the [files] copy
// source must not move because upstream's default branch differs from origin's.
func mainWorktreeBranch() string {
	if name, ok := remoteDefaultBranch(defaultRemote); ok {
		return name
	}
	return "main"
}

func getRepoInfo() (repoInfo, error) {
	cmd := exec.Command("git", "rev-parse", "--show-toplevel")
	output, err := cmd.Output()
	var repoRoot string
	isBare := false
	if err == nil {
		repoRoot = strings.TrimSpace(string(output))
	} else {
		cmd = exec.Command("git", "rev-parse", "--is-bare-repository")
		output, err = cmd.Output()
		if err != nil || strings.TrimSpace(string(output)) != "true" {
			return repoInfo{}, fmt.Errorf("not in a git repository")
		}
		isBare = true
		cmd = exec.Command("git", "rev-parse", "--absolute-git-dir")
		output, err = cmd.Output()
		if err != nil {
			return repoInfo{}, fmt.Errorf("not in a git repository")
		}
		repoRoot = strings.TrimSpace(string(output))
	}
	repoName := ""
	// The repository's identity (and so {.repo.Owner}/{.repo.Name} in worktree
	// paths) always comes from origin, never from the configured remote:
	// setting wt.remote, or running `gh repo set-default`, must not move where
	// existing worktrees live.
	originURL := ""
	if u, err := remoteURL(defaultRemote); err == nil {
		originURL = u
		if parsed, ok := parseRemoteURL(originURL); ok {
			repoName = parsed.Name
		}
	}
	if repoName == "" {
		repoName = strings.TrimSuffix(filepath.Base(repoRoot), ".git")
		if commonCmd := exec.Command("git", "rev-parse", "--git-common-dir"); commonCmd != nil {
			if commonOutput, commonErr := commonCmd.Output(); commonErr == nil {
				commonDir := strings.TrimSpace(string(commonOutput))
				if commonDir != "" {
					if !filepath.IsAbs(commonDir) {
						commonDir = filepath.Join(repoRoot, commonDir)
					}
					commonDir = filepath.Clean(commonDir)
					base := filepath.Base(commonDir)
					if base == ".git" {
						repoName = filepath.Base(filepath.Dir(commonDir))
					} else {
						repoName = strings.TrimSuffix(base, ".git")
					}
				}
			}
		}
	}
	info := repoInfo{
		Main: getMainWorktreePath(mainWorktreeBranch(), repoName, repoRoot, isBare),
		Name: repoName,
	}

	if originURL != "" {
		if parsed, ok := parseRemoteURL(originURL); ok {
			info.Host = parsed.Host
			info.Owner = parsed.Owner
		}
	}

	return info, nil
}

func getMainWorktreePath(defaultBranch, repoName, repoRoot string, isBare bool) string {
	cmd := exec.Command("git", "worktree", "list", "--porcelain")
	output, err := cmd.Output()
	if err == nil {
		type entry struct {
			path   string
			branch string
		}
		var entries []entry
		var current entry
		for _, line := range strings.Split(string(output), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			if strings.HasPrefix(line, "worktree ") {
				if current.path != "" {
					entries = append(entries, current)
				}
				current = entry{path: strings.TrimPrefix(line, "worktree ")}
				continue
			}
			if strings.HasPrefix(line, "branch ") {
				current.branch = strings.TrimPrefix(line, "branch ")
			}
		}
		if current.path != "" {
			entries = append(entries, current)
		}
		if defaultBranch != "" {
			target := "refs/heads/" + defaultBranch
			for _, e := range entries {
				if e.branch == target {
					return e.path
				}
			}
		}
		for _, e := range entries {
			if filepath.Base(e.path) == repoName {
				return e.path
			}
		}
		for _, e := range entries {
			if stat, err := os.Stat(filepath.Join(e.path, ".git")); err == nil && stat.IsDir() {
				return e.path
			}
		}
		if len(entries) > 0 {
			return entries[0].path
		}
	}

	if isBare {
		return filepath.Join(filepath.Dir(repoRoot), repoName)
	}
	return repoRoot
}

func parseRemoteURL(remoteURL string) (repoInfo, bool) {
	trimmed := strings.TrimSpace(remoteURL)
	if trimmed == "" {
		return repoInfo{}, false
	}

	if strings.Contains(trimmed, "://") {
		parsed, err := url.Parse(trimmed)
		if err != nil || parsed.Hostname() == "" {
			return repoInfo{}, false
		}
		host := parsed.Hostname()
		path := strings.Trim(parsed.Path, "/")
		parts := strings.Split(path, "/")
		if len(parts) < 2 {
			return repoInfo{}, false
		}
		repo := strings.TrimSuffix(parts[len(parts)-1], ".git")
		owner := strings.Join(parts[:len(parts)-1], "/")
		return repoInfo{Host: host, Owner: owner, Name: repo}, true
	}

	if scpLike := strings.SplitN(trimmed, ":", 2); len(scpLike) == 2 && isSCPLikeHost(scpLike[0]) {
		hostPart := scpLike[0]
		path := scpLike[1]
		if atIdx := strings.LastIndex(hostPart, "@"); atIdx != -1 {
			hostPart = hostPart[atIdx+1:]
		}
		host := hostPart
		parts := strings.Split(strings.Trim(path, "/"), "/")
		if len(parts) < 2 {
			return repoInfo{}, false
		}
		repo := strings.TrimSuffix(parts[len(parts)-1], ".git")
		owner := strings.Join(parts[:len(parts)-1], "/")
		return repoInfo{Host: host, Owner: owner, Name: repo}, true
	}

	return repoInfo{}, false
}

// isSCPLikeHost reports whether the part before the first colon can be the host
// of an scp-like remote ("git@host:owner/repo.git"), following git's own rules:
// the colon must come before any slash, and a single character before it is a
// Windows drive letter, not a host. Without this, a local path such as
// "C:/src/repo" or "../rel:name/repo" parses as a remote whose host is the
// leading path component.
func isSCPLikeHost(hostPart string) bool {
	if strings.ContainsAny(hostPart, `/\`) {
		return false
	}
	if atIdx := strings.LastIndex(hostPart, "@"); atIdx != -1 {
		hostPart = hostPart[atIdx+1:]
	}
	return len(hostPart) > 1
}

type RemoteType int

const (
	RemoteGitHub RemoteType = iota
	RemoteGitLab
	RemoteUnknown
)

func getPRNumber(input string) (string, error) {
	githubRegex := regexp.MustCompile(`^https://github\.com/.*/pull/([0-9]+)`)
	if matches := githubRegex.FindStringSubmatch(input); matches != nil {
		return matches[1], nil
	}

	gitlabRegex := regexp.MustCompile(`^https://gitlab\.com/.*/-/merge_requests/([0-9]+)`)
	if matches := gitlabRegex.FindStringSubmatch(input); matches != nil {
		return matches[1], nil
	}

	numRegex := regexp.MustCompile(`^[0-9]+$`)
	if numRegex.MatchString(input) {
		return input, nil
	}

	return "", fmt.Errorf("invalid PR/MR number or URL: %s", input)
}

func worktreeExists(branch string) (string, bool) {
	entries, err := getWorktreeListPorcelain()
	if err != nil {
		return "", false
	}

	return findWorktreeByBranch(entries, branch, filesystemCaseInsensitive(".") || filesystemCaseInsensitive(worktreeRoot))
}

func findWorktreeByBranch(entries []worktreeListEntry, branch string, caseInsensitive bool) (string, bool) {
	if branch == "" {
		return "", false
	}

	for _, entry := range entries {
		if entry.Branch == branch {
			return entry.Path, true
		}
	}

	if caseInsensitive {
		for _, entry := range entries {
			if strings.EqualFold(entry.Branch, branch) {
				return entry.Path, true
			}
		}
	}

	return "", false
}

// branchExists reports whether the branch exists locally or on any remote.
//
// Any remote, not just the configured one: in a fork workflow wt.remote names
// the repository PRs target, while your own branches live on your fork.
func branchExists(branch string) bool {
	return localBranchExists(branch) || trackingSourceFor(branch) != ""
}

// trackingSourceFor returns the remote-tracking ref a new local branch should
// start from, fully qualified ("refs/remotes/<remote>/<branch>") so a local
// branch that happens to be called "<remote>/<branch>" cannot shadow it, or ""
// if no remote has the branch.
//
// The configured remote is preferred, then origin, then any other remote in the
// order git lists them. Choosing explicitly rather than leaving it to git's
// DWIM matters once there are several remotes: `git worktree add <path> feat`
// refuses outright when both origin and upstream have a "feat".
func trackingSourceFor(branch string) string {
	candidates := []string{currentRemote(), defaultRemote}
	candidates = append(candidates, remoteNames()...)
	seen := map[string]bool{}
	for _, remote := range candidates {
		if seen[remote] {
			continue
		}
		seen[remote] = true
		if remoteBranchExists(remote, branch) {
			return "refs/remotes/" + remote + "/" + branch
		}
	}
	return ""
}

func localBranchExists(branch string) bool {
	return exec.Command("git", "show-ref", "--verify", "--quiet", fmt.Sprintf("refs/heads/%s", branch)).Run() == nil
}

func remoteBranchExists(remote, branch string) bool {
	return exec.Command("git", "show-ref", "--verify", "--quiet", fmt.Sprintf("refs/remotes/%s/%s", remote, branch)).Run() == nil
}

// matchRemoteBranch parses git ls-remote --heads output and returns the
// correctly-cased branch name if a case-insensitive match is found.
func matchRemoteBranch(branch string, lsRemoteOutput string) string {
	lowerBranch := strings.ToLower(branch)
	for _, line := range strings.Split(lsRemoteOutput, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 2)
		if len(parts) != 2 {
			continue
		}
		ref := strings.TrimPrefix(parts[1], "refs/heads/")
		if strings.ToLower(ref) == lowerBranch {
			return ref
		}
	}
	return branch
}

// resolveRemoteBranchCase calls git ls-remote and resolves the branch name
// using case-insensitive matching.
//
// An exact local branch is kept as typed. Otherwise the configured remote is
// asked first, then origin: in a fork workflow your own branches live on
// origin, and those are the ones you are most likely to mistype.
func resolveRemoteBranchCase(branch string) string {
	if localBranchExists(branch) {
		return branch
	}
	remotes := []string{currentRemote()}
	if remotes[0] != defaultRemote {
		remotes = append(remotes, defaultRemote)
	}
	for _, remote := range remotes {
		output, err := exec.Command("git", "ls-remote", "--heads", remote).Output()
		if err != nil {
			continue
		}
		if lsRemoteHasBranch(branch, string(output)) {
			return branch
		}
		if resolved := matchRemoteBranch(branch, string(output)); resolved != branch {
			return resolved
		}
	}
	return branch
}

// lsRemoteHasBranch reports whether ls-remote output lists exactly this branch.
func lsRemoteHasBranch(branch, lsRemoteOutput string) bool {
	return !isRemoteBranchDeletedFromOutput(branch, lsRemoteOutput)
}

// getAvailableBranches lists local and remote-tracking branches by short name,
// for interactive checkout.
//
// The remote name is stripped for every configured remote, not just origin, so
// a branch that only exists on "upstream" or a fork shows as "feat" — the name
// `wt checkout` accepts, which then picks the remote to track (see
// trackingSourceFor). Remote-tracking refs outside any configured remote keep
// their short name, as `git branch -a` would show it.
func getAvailableBranches() ([]string, error) {
	cmd := exec.Command("git", "for-each-ref", "--format=%(refname)", "refs/heads/", "refs/remotes/")
	output, err := cmd.Output()
	if err != nil {
		return nil, err
	}

	remotes := remoteNames()
	branchMap := make(map[string]bool)
	for _, line := range strings.Split(string(output), "\n") {
		ref := strings.TrimSpace(line)
		var branch string
		switch {
		case strings.HasPrefix(ref, "refs/heads/"):
			branch = strings.TrimPrefix(ref, "refs/heads/")
		case strings.HasPrefix(ref, "refs/remotes/"):
			branch = strings.TrimPrefix(ref, "refs/remotes/")
			for _, remote := range remotes {
				if strings.HasPrefix(branch, remote+"/") {
					branch = strings.TrimPrefix(branch, remote+"/")
					break
				}
			}
			if branch == "HEAD" || strings.HasSuffix(branch, "/HEAD") {
				continue
			}
		default:
			continue
		}
		if branch != "" {
			branchMap[branch] = true
		}
	}

	branches := []string{}
	for branch := range branchMap {
		branches = append(branches, branch)
	}

	return branches, nil
}

func getExistingWorktreeBranches() ([]string, error) {
	cmd := exec.Command("git", "worktree", "list")
	output, err := cmd.Output()
	if err != nil {
		return nil, err
	}

	branches := []string{}
	lines := strings.Split(string(output), "\n")
	for _, line := range lines[1:] { // Skip first line (main worktree)
		if line == "" {
			continue
		}
		if matches := regexp.MustCompile(`\[([^\]]+)\]`).FindStringSubmatch(line); matches != nil {
			branches = append(branches, matches[1])
		}
	}
	return branches, nil
}

func getMergedBranches(base string) ([]string, error) {
	cmd := exec.Command("git", "branch", "--merged", base, "--format=%(refname:short)")
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("failed to get merged branches: %w", err)
	}

	var branches []string
	for _, line := range strings.Split(string(output), "\n") {
		branch := strings.TrimSpace(line)
		if branch == "" || branch == base || branch == "main" || branch == "master" {
			continue
		}
		branches = append(branches, branch)
	}
	return branches, nil
}

func parsePROutput(output string) ([]string, []string) {
	var numbers []string
	var labels []string
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 2)
		if len(parts) == 2 {
			numbers = append(numbers, parts[0])
			labels = append(labels, fmt.Sprintf("#%s: %s", parts[0], parts[1]))
		}
	}
	return numbers, labels
}

func getOpenPRs(repo string) ([]string, []string, error) {
	cmd := exec.Command("gh", withRepoArg([]string{"pr", "list", "--json", "number,title", "--jq", ".[] | \"\\(.number)\\t\\(.title)\""}, repo)...)
	output, err := cmd.Output()
	if err != nil {
		return nil, nil, err
	}

	numbers, labels := parsePROutput(string(output))
	return numbers, labels, nil
}

func parseMROutput(output string) ([]string, []string) {
	var numbers []string
	var labels []string
	mrRegex := regexp.MustCompile(`^!(\d+)\s+[^\s]+\s+(.+?)\s+\(`)
	for _, line := range strings.Split(output, "\n") {
		if matches := mrRegex.FindStringSubmatch(line); matches != nil {
			numbers = append(numbers, matches[1])
			labels = append(labels, fmt.Sprintf("!%s: %s", matches[1], strings.TrimSpace(matches[2])))
		}
	}
	return numbers, labels
}

func getOpenMRs(repo string) ([]string, []string, error) {
	cmd := exec.Command("glab", withRepoArg([]string{"mr", "list"}, repo)...)
	output, err := cmd.Output()
	if err != nil {
		return nil, nil, err
	}

	numbers, labels := parseMROutput(string(output))
	return numbers, labels, nil
}

// parseGitHubBranchName extracts the branch name from gh pr view JSON output.
func parseGitHubBranchName(jsonOutput string) (string, error) {
	var result struct {
		HeadRefName string `json:"headRefName"`
	}
	if err := json.Unmarshal([]byte(jsonOutput), &result); err != nil {
		return "", fmt.Errorf("failed to parse GitHub PR JSON: %w", err)
	}
	if result.HeadRefName == "" {
		return "", fmt.Errorf("empty branch name in GitHub PR response")
	}
	return result.HeadRefName, nil
}

// parseGitLabBranchName extracts the branch name from glab mr view JSON output.
func parseGitLabBranchName(jsonOutput string) (string, error) {
	var result struct {
		SourceBranch string `json:"source_branch"`
	}
	if err := json.Unmarshal([]byte(jsonOutput), &result); err != nil {
		return "", fmt.Errorf("failed to parse GitLab MR JSON: %w", err)
	}
	if result.SourceBranch == "" {
		return "", fmt.Errorf("empty branch name in GitLab MR response")
	}
	return result.SourceBranch, nil
}

// getPRBranchName looks up the actual branch name for a PR/MR using the gh/glab CLI.
//
// repo, when non-empty, is passed as --repo so the lookup happens in the
// repository behind the configured remote (see forgeRepoArg).
func getPRBranchName(prNumber string, remoteType RemoteType, repo string) (string, error) {
	switch remoteType {
	case RemoteGitHub:
		cmd := exec.Command("gh", withRepoArg([]string{"pr", "view", prNumber, "--json", "headRefName"}, repo)...)
		output, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("failed to get PR branch name: %w", err)
		}
		return parseGitHubBranchName(string(output))
	case RemoteGitLab:
		cmd := exec.Command("glab", withRepoArg([]string{"mr", "view", prNumber, "--output", "json"}, repo)...)
		output, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("failed to get MR branch name: %w", err)
		}
		return parseGitLabBranchName(string(output))
	default:
		return "", fmt.Errorf("invalid remote type")
	}
}

type worktreeListEntry struct {
	Path     string `json:"path"`
	HEAD     string `json:"head,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Bare     bool   `json:"bare,omitempty"`
	Detached bool   `json:"detached,omitempty"`
	Locked   string `json:"locked,omitempty"`
	Prunable string `json:"prunable,omitempty"`
}

func getWorktreeListPorcelain() ([]worktreeListEntry, error) {
	cmd := exec.Command("git", "worktree", "list", "--porcelain")
	output, err := cmd.Output()
	if err != nil {
		return nil, err
	}

	entries := make([]worktreeListEntry, 0)
	current := worktreeListEntry{}

	for _, rawLine := range strings.Split(string(output), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			if current.Path != "" {
				entries = append(entries, current)
				current = worktreeListEntry{}
			}
			continue
		}

		switch {
		case strings.HasPrefix(line, "worktree "):
			if current.Path != "" {
				entries = append(entries, current)
			}
			current = worktreeListEntry{Path: strings.TrimPrefix(line, "worktree ")}
		case strings.HasPrefix(line, "HEAD "):
			current.HEAD = strings.TrimPrefix(line, "HEAD ")
		case strings.HasPrefix(line, "branch "):
			branch := strings.TrimPrefix(line, "branch ")
			current.Branch = strings.TrimPrefix(branch, "refs/heads/")
		case line == "bare":
			current.Bare = true
		case line == "detached":
			current.Detached = true
		case strings.HasPrefix(line, "locked"):
			current.Locked = strings.TrimSpace(strings.TrimPrefix(line, "locked"))
		case strings.HasPrefix(line, "prunable"):
			current.Prunable = strings.TrimSpace(strings.TrimPrefix(line, "prunable"))
		}
	}

	if current.Path != "" {
		entries = append(entries, current)
	}

	return entries, nil
}

func isDirEmpty(path string) (bool, error) {
	dir, err := os.Open(path)
	switch {
	case os.IsNotExist(err):
		return true, nil
	case err != nil:
		return false, err
	}
	defer func() { _ = dir.Close() }()

	_, err = dir.Readdirnames(1)
	if err == io.EOF {
		return true, nil
	}
	return false, err
}
