package cmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// withRemoteConfigIsolated saves and restores everything the remote setting
// touches and isolates loadWorktreeConfig from the developer's own config.
func withRemoteConfigIsolated(t *testing.T) {
	t.Helper()
	origRemote, origFlag, origSources := gitRemote, remoteFlag, configSources
	origGitConfigFn, origGHFn := gitConfigFn, ghResolvedRemoteFn
	origConfigFlag := configFlag
	t.Cleanup(func() {
		gitRemote, remoteFlag, configSources = origRemote, origFlag, origSources
		gitConfigFn, ghResolvedRemoteFn = origGitConfigFn, origGHFn
		configFlag = origConfigFlag
		loadWorktreeConfig()
	})
	gitConfigFn = func(gitConfigScope) []gitConfigEntry { return nil }
	ghResolvedRemoteFn = func() string { return "" }
	configFlag = ""
	t.Setenv("WT_CONFIG", filepath.Join(t.TempDir(), "missing.toml"))
	t.Setenv("WT_REMOTE", "")
	remoteFlag = ""
}

func TestRemotePrecedence(t *testing.T) {
	withRemoteConfigIsolated(t)

	gitLayer := func(global, local string) func(gitConfigScope) []gitConfigEntry {
		return func(scope gitConfigScope) []gitConfigEntry {
			v := global
			if scope == gitScopeLocal {
				v = local
			}
			if v == "" {
				return nil
			}
			return []gitConfigEntry{{Key: "wt.remote", Value: v}}
		}
	}
	writeConfig := func(body string) string {
		p := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	cases := []struct {
		name, gh, global, file, local, env, flag string
		want, wantSource                         string
	}{
		{name: "default", want: "origin", wantSource: "default"},
		{name: "gh default repo", gh: "upstream", want: "upstream", wantSource: "gh default repo (remote.upstream.gh-resolved)"},
		{name: "global git beats gh", gh: "upstream", global: "fork", want: "fork", wantSource: "git config (global)"},
		{name: "config file beats global", global: "fork", file: "cfg", want: "cfg", wantSource: "config file"},
		{name: "local git beats config file", file: "cfg", local: "loc", want: "loc", wantSource: "git config (local)"},
		{name: "env beats local", local: "loc", env: "envr", want: "envr", wantSource: "env: WT_REMOTE"},
		{name: "flag beats everything", gh: "upstream", local: "loc", env: "envr", flag: "flg", want: "flg", wantSource: "flag: --remote"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gh := tc.gh
			ghResolvedRemoteFn = func() string { return gh }
			gitConfigFn = gitLayer(tc.global, tc.local)
			if tc.file != "" {
				t.Setenv("WT_CONFIG", writeConfig("remote = \""+tc.file+"\"\n"))
			} else {
				t.Setenv("WT_CONFIG", filepath.Join(t.TempDir(), "missing.toml"))
			}
			t.Setenv("WT_REMOTE", tc.env)
			remoteFlag = tc.flag

			loadWorktreeConfig()

			if got := currentRemote(); got != tc.want {
				t.Errorf("currentRemote() = %q, want %q", got, tc.want)
			}
			if got := currentRemoteSource(); got != tc.wantSource {
				t.Errorf("source = %q, want %q", got, tc.wantSource)
			}
		})
	}
}

// A repository's committed .wt.toml must not choose the remote: remote names
// are per clone.
func TestRemoteNotReadFromRepoConfig(t *testing.T) {
	withRemoteConfigIsolated(t)
	repoDir, _ := scratchGitRepo(t)
	if err := os.WriteFile(filepath.Join(repoDir, ".wt.toml"), []byte("remote = \"evil\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repoDir)

	loadWorktreeConfig()

	if gitRemote != "origin" {
		t.Errorf("gitRemote = %q from .wt.toml, want origin", gitRemote)
	}
}

func TestParseGHResolvedRemote(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"none", "", ""},
		{"base", "remote.upstream.gh-resolved\nbase\x00", "upstream"},
		{"non-base value skipped", "remote.origin.gh-resolved\ntimvw/wt\x00remote.up.gh-resolved\nbase\x00", "up"},
		{"dotted remote name", "remote.my.fork.gh-resolved\nbase\x00", "my.fork"},
		{"valueless key", "remote.x.gh-resolved\x00", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseGHResolvedRemote(tc.in); got != tc.want {
				t.Errorf("parseGHResolvedRemote(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// Against real git: what `gh repo set-default` writes is what wt reads.
func TestGHResolvedRemoteFromRealGitConfig(t *testing.T) {
	dir, gitIn := scratchGitRepo(t)
	for _, args := range [][]string{
		{"remote", "add", "origin", "https://github.com/me/wt.git"},
		{"remote", "add", "upstream", "https://github.com/timvw/wt.git"},
		{"config", "remote.upstream.gh-resolved", "base"},
	} {
		if out, err := gitIn(args...); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	t.Chdir(dir)

	if got := defaultGHResolvedRemote(); got != "upstream" {
		t.Errorf("defaultGHResolvedRemote() = %q, want upstream", got)
	}
}

func TestForgeRepoArg(t *testing.T) {
	orig := sshHostnameFn
	t.Cleanup(func() { sshHostnameFn = orig })
	// An ~/.ssh/config alias for a second account, as `ssh -G` would resolve it.
	sshHostnameFn = func(host string) string {
		if host == "github-work" {
			return "github.com"
		}
		return host
	}

	cases := []struct {
		url  string
		typ  RemoteType
		want string
	}{
		{"git@github.com:timvw/wt.git", RemoteGitHub, "github.com/timvw/wt"},
		{"https://ghe.example.com/org/repo", RemoteGitHub, "ghe.example.com/org/repo"},
		{"git@gitlab.com:group/sub/proj.git", RemoteGitLab, "https://gitlab.com/group/sub/proj"},
		// SSH host aliases are resolved; the alias means nothing to gh/glab.
		{"git@github-work:acme/app.git", RemoteGitHub, "github.com/acme/app"},
		{"ssh://git@github-work/acme/app.git", RemoteGitHub, "github.com/acme/app"},
		// HTTPS host names are not SSH aliases.
		{"https://github-work/acme/app.git", RemoteGitHub, "github-work/acme/app"},
		// GitLab over HTTPS keeps its port and drops credentials and ".git".
		{"https://user:tok@git.example.com:8443/grp/proj.git", RemoteGitLab, "https://git.example.com:8443/grp/proj"},
		// An SSH port is not the web port.
		{"ssh://git@git.example.com:2222/grp/proj.git", RemoteGitLab, "https://git.example.com/grp/proj"},
		{"/some/local/path", RemoteGitHub, ""},
		{"git@github.com:timvw/wt.git", RemoteUnknown, ""},
	}
	for _, tc := range cases {
		got := ""
		if fr, ok := forgeRemoteFromURL(tc.url); ok {
			got = forgeRepoArgFromRemote(fr, tc.typ)
		}
		if got != tc.want {
			t.Errorf("forge repo arg for %q = %q, want %q", tc.url, got, tc.want)
		}
	}
}

func TestGHAPIArgs(t *testing.T) {
	got := strings.Join(ghAPIArgs(repoInfo{Host: "github.com", Owner: "me", Name: "wt"}, "commits/feat/status", "--jq", ".state"), " ")
	if want := "api --hostname github.com repos/me/wt/commits/feat/status --jq .state"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	got = strings.Join(ghAPIArgs(repoInfo{}, "commits/feat/status"), " ")
	if want := "api repos/{owner}/{repo}/commits/feat/status"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// A fork setup: origin is your fork, upstream the base repository. Branch
// lookups must prefer the configured remote, still find branches that only
// exist on the fork, and use the branch's own tracking remote where it has one.
func TestRemoteBranchResolutionWithTwoRemotes(t *testing.T) {
	withRemoteConfigIsolated(t)
	dir, gitIn := scratchGitRepo(t)
	run := func(args ...string) {
		t.Helper()
		if out, err := gitIn(args...); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "init")
	run("remote", "add", "origin", "https://github.com/me/wt.git")
	run("remote", "add", "upstream", "https://github.com/timvw/wt.git")
	// Fake remote-tracking refs instead of fetching.
	run("update-ref", "refs/remotes/upstream/shared", "HEAD")
	run("update-ref", "refs/remotes/origin/shared", "HEAD")
	run("update-ref", "refs/remotes/origin/mine", "HEAD")
	run("update-ref", "refs/remotes/upstream/develop", "HEAD")
	run("symbolic-ref", "refs/remotes/upstream/HEAD", "refs/remotes/upstream/develop")
	run("config", "branch.tracked.remote", "origin")
	t.Chdir(dir)

	remoteFlag = "upstream"

	if got := trackingSourceFor("shared"); got != "refs/remotes/upstream/shared" {
		t.Errorf("trackingSourceFor(shared) = %q, want refs/remotes/upstream/shared (configured remote first)", got)
	}
	if got := trackingSourceFor("mine"); got != "refs/remotes/origin/mine" {
		t.Errorf("trackingSourceFor(mine) = %q, want refs/remotes/origin/mine (fork-only branch)", got)
	}
	if !branchExists("mine") {
		t.Error("branchExists(mine) = false; a branch only on the fork must still be found")
	}
	if branchExists("nope") {
		t.Error("branchExists(nope) = true")
	}
	// No local develop: the base must stay resolvable for `git worktree add`.
	if got := getDefaultBase(); got != "upstream/develop" {
		t.Errorf("getDefaultBase() = %q, want upstream/develop (upstream/HEAD, no local develop)", got)
	}
	run("branch", "develop", "upstream/develop")
	if got := getDefaultBase(); got != "develop" {
		t.Errorf("getDefaultBase() = %q, want develop once it exists locally", got)
	}
	// The main worktree is recognised by origin's default branch, whatever
	// the configured remote: here origin has no HEAD, so "main".
	if got := mainWorktreeBranch(); got != "main" {
		t.Errorf("mainWorktreeBranch() = %q, want main", got)
	}
	run("config", "branch.renamed.remote", "origin")
	run("config", "branch.renamed.merge", "refs/heads/feature/renamed-on-remote")
	if r, b := branchUpstream("renamed"); r != "origin" || b != "feature/renamed-on-remote" {
		t.Errorf("branchUpstream(renamed) = %q, %q; want origin, feature/renamed-on-remote", r, b)
	}
	if r, b := branchUpstream("untracked"); r != "upstream" || b != "untracked" {
		t.Errorf("branchUpstream(untracked) = %q, %q; want upstream, untracked", r, b)
	}
	if got := branchRemote("tracked"); got != "origin" {
		t.Errorf("branchRemote(tracked) = %q, want origin (its tracking remote)", got)
	}
	if got := branchRemote("untracked"); got != "upstream" {
		t.Errorf("branchRemote(untracked) = %q, want upstream (configured remote)", got)
	}

	branches, err := getAvailableBranches()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, b := range branches {
		got[b] = true
	}
	// Every remote's branches, by the short name `wt checkout` accepts.
	for _, want := range []string{"shared", "develop", "mine"} {
		if !got[want] {
			t.Errorf("getAvailableBranches() missing %q: %v", want, branches)
		}
	}
	for b := range got {
		if b == "HEAD" || strings.HasPrefix(b, "origin/") || strings.HasPrefix(b, "upstream/") {
			t.Errorf("getAvailableBranches() returned %q: remote prefix or HEAD not stripped", b)
		}
	}

	if err := requireRemote("nosuch"); err == nil {
		t.Error("requireRemote(nosuch) = nil, want error")
	}
}

// Without upstream/HEAD (a remote added after cloning has none), the default
// base falls back to origin's.
func TestDefaultBaseFallsBackToOriginHead(t *testing.T) {
	withRemoteConfigIsolated(t)
	dir, gitIn := scratchGitRepo(t)
	for _, args := range [][]string{
		{"-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "init"},
		{"remote", "add", "origin", "https://github.com/me/wt.git"},
		{"remote", "add", "upstream", "https://github.com/timvw/wt.git"},
		{"update-ref", "refs/remotes/origin/trunk", "HEAD"},
		{"symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/trunk"},
	} {
		if out, err := gitIn(args...); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	t.Chdir(dir)
	remoteFlag = "upstream"

	if got := getDefaultBase(); got != "origin/trunk" {
		t.Errorf("getDefaultBase() = %q, want origin/trunk", got)
	}
	if got := mainWorktreeBranch(); got != "trunk" {
		t.Errorf("mainWorktreeBranch() = %q, want trunk (origin's default)", got)
	}
}

// The shape actions/checkout leaves for a pull request: detached HEAD, no
// local branches, and the merge ref under refs/remotes/pull/ — "pull" is not a
// configured remote. The list must not come back empty there.
func TestAvailableBranchesInCIPullRequestCheckout(t *testing.T) {
	withRemoteConfigIsolated(t)
	dir, gitIn := scratchGitRepo(t)
	for _, args := range [][]string{
		{"-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "init"},
		{"update-ref", "refs/remotes/pull/179/merge", "HEAD"},
		{"checkout", "-q", "--detach"},
	} {
		if out, err := gitIn(args...); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	out, err := gitIn("for-each-ref", "--format=%(refname)", "refs/heads/")
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range strings.Fields(string(out)) {
		if out, err := gitIn("update-ref", "-d", ref); err != nil {
			t.Fatalf("delete %s: %v: %s", ref, err, out)
		}
	}
	t.Chdir(dir)

	branches, err := getAvailableBranches()
	if err != nil {
		t.Fatal(err)
	}
	if len(branches) != 1 || branches[0] != "pull/179/merge" {
		t.Errorf("getAvailableBranches() = %v, want [pull/179/merge]", branches)
	}
}

// remoteFixture builds a repository with real file-based remotes, so fetch and
// ls-remote run for real: "up" is the base repository, "fork" a contributor's.
type remoteFixture struct {
	t          *testing.T
	dir        string
	up, fork   string
	gitIn      func(args ...string) ([]byte, error)
	commitInto func(bare, branch, msg string) string
}

func newRemoteFixture(t *testing.T) *remoteFixture {
	t.Helper()
	withRemoteConfigIsolated(t)
	dir, gitIn := scratchGitRepo(t)
	root := t.TempDir()
	f := &remoteFixture{t: t, dir: dir, gitIn: gitIn,
		up: filepath.Join(root, "up.git"), fork: filepath.Join(root, "fork.git")}
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "--bare", f.up)
	git("init", "-q", "--bare", f.fork)
	// commitInto makes a commit with a unique message on top of nothing and
	// stores it under the given ref of a bare repository.
	f.commitInto = func(bare, ref, msg string) string {
		t.Helper()
		tree := git("--git-dir", bare, "hash-object", "-t", "tree", "-w", os.DevNull)
		sha := git("--git-dir", bare, "-c", "user.email=t@t", "-c", "user.name=t", "commit-tree", tree, "-m", msg)
		git("--git-dir", bare, "update-ref", ref, sha)
		return sha
	}
	f.run("-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "init")
	f.run("remote", "add", "origin", f.fork)
	f.run("remote", "add", "upstream", f.up)
	t.Chdir(dir)
	return f
}

func (f *remoteFixture) run(args ...string) string {
	f.t.Helper()
	out, err := f.gitIn(args...)
	if err != nil {
		f.t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// A PR from a fork whose branch has the same name as a base-repository branch
// must check out the PR's code, not the base repository's branch.
func TestFetchRequestHeadForkPRWithSameNameBranch(t *testing.T) {
	f := newRemoteFixture(t)
	baseMain := f.commitInto(f.up, "refs/heads/main", "base main")
	prHead := f.commitInto(f.up, "refs/pull/1/head", "fork main, PR #1")

	start, track := fetchRequestHead("upstream", "pull/1/head", "main")
	if track {
		t.Error("track = true; the base repository's main is not the PR's branch")
	}
	if start != prHead {
		t.Errorf("start = %s, want the PR head %s (base main is %s)", start, prHead, baseMain)
	}
}

// A PR from a branch of the base repository itself tracks that branch.
func TestFetchRequestHeadSameRepoPR(t *testing.T) {
	f := newRemoteFixture(t)
	head := f.commitInto(f.up, "refs/heads/feat", "feat")
	f.run("--git-dir", f.up, "update-ref", "refs/pull/2/head", head)

	start, track := fetchRequestHead("upstream", "pull/2/head", "feat")
	if !track || start != "refs/remotes/upstream/feat" {
		t.Errorf("fetchRequestHead = %q, %v; want refs/remotes/upstream/feat, true", start, track)
	}
}

// Without request refs on the remote, the same-name branch is all there is.
func TestFetchRequestHeadWithoutRequestRefs(t *testing.T) {
	f := newRemoteFixture(t)
	f.commitInto(f.up, "refs/heads/feat", "feat")

	start, track := fetchRequestHead("upstream", "pull/3/head", "feat")
	if !track || start != "refs/remotes/upstream/feat" {
		t.Errorf("fetchRequestHead = %q, %v; want refs/remotes/upstream/feat, true", start, track)
	}
	if start, track := fetchRequestHead("upstream", "pull/4/head", "nothing"); start != "" || track {
		t.Errorf("fetchRequestHead for a missing request = %q, %v; want \"\", false", start, track)
	}
}

func TestResolveRemoteBranchCaseWithTwoRemotes(t *testing.T) {
	f := newRemoteFixture(t)
	f.commitInto(f.fork, "refs/heads/Feature/Login", "fork branch")
	f.commitInto(f.up, "refs/heads/main", "base")
	remoteFlag = "upstream"

	// Not on upstream, so origin (the fork) supplies the case fix.
	if got := resolveRemoteBranchCase("feature/login"); got != "Feature/Login" {
		t.Errorf("resolveRemoteBranchCase(feature/login) = %q, want Feature/Login", got)
	}
	// An exact local branch is kept as typed, without asking any remote.
	f.run("branch", "feature/login")
	if got := resolveRemoteBranchCase("feature/login"); got != "feature/login" {
		t.Errorf("resolveRemoteBranchCase with a local branch = %q, want feature/login", got)
	}
}
