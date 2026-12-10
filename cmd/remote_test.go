package cmd

import (
	"os"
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

func TestForgeRepoArgFromURL(t *testing.T) {
	cases := []struct {
		url  string
		typ  RemoteType
		want string
	}{
		{"git@github.com:timvw/wt.git", RemoteGitHub, "github.com/timvw/wt"},
		{"https://ghe.example.com/org/repo", RemoteGitHub, "ghe.example.com/org/repo"},
		{"git@gitlab.com:group/sub/proj.git", RemoteGitLab, "https://gitlab.com/group/sub/proj"},
		{"/some/local/path", RemoteGitHub, ""},
		{"git@github.com:timvw/wt.git", RemoteUnknown, ""},
	}
	for _, tc := range cases {
		if got := forgeRepoArgFromURL(tc.url, tc.typ); got != tc.want {
			t.Errorf("forgeRepoArgFromURL(%q) = %q, want %q", tc.url, got, tc.want)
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

	if got := trackingSourceFor("shared"); got != "upstream/shared" {
		t.Errorf("trackingSourceFor(shared) = %q, want upstream/shared (configured remote first)", got)
	}
	if got := trackingSourceFor("mine"); got != "origin/mine" {
		t.Errorf("trackingSourceFor(mine) = %q, want origin/mine (fork-only branch)", got)
	}
	if !branchExists("mine") {
		t.Error("branchExists(mine) = false; a branch only on the fork must still be found")
	}
	if branchExists("nope") {
		t.Error("branchExists(nope) = true")
	}
	if got := getDefaultBase(); got != "develop" {
		t.Errorf("getDefaultBase() = %q, want develop (upstream/HEAD)", got)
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

	if got := getDefaultBase(); got != "trunk" {
		t.Errorf("getDefaultBase() = %q, want trunk", got)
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
