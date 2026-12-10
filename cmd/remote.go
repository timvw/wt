package cmd

import (
	"fmt"
	"os/exec"
	"strings"
)

// defaultRemote is the remote wt uses when nothing else names one.
const defaultRemote = "origin"

// gitRemote is the configured remote: the repository pull/merge requests are
// opened against, and the one whose default branch is the default base.
//
// In a fork workflow that is usually "upstream", with "origin" being your
// fork. It is resolved by loadWorktreeConfig through the ordinary precedence
// chain (see applyGitConfig and the env layer), with one extra layer just above
// the built-in default: the remote `gh repo set-default` marked as the base
// repository. That makes a repository already set up for gh work with wt
// unchanged, while any wt setting still wins over it.
//
// Deliberately NOT read from a repository's .wt.toml: remote names belong to
// each clone (your "upstream" is someone else's "origin"), so a committed value
// would be wrong for half the people who clone the repository.
var gitRemote = defaultRemote

// remoteFlag is the --remote/-r flag on `wt pr` and `wt mr`. It overrides every
// configured layer for one invocation.
var remoteFlag string

// ghResolvedRemoteFn returns the remote marked as the base repository by
// `gh repo set-default`, or "" if there is none. A variable so tests can stub it.
var ghResolvedRemoteFn = defaultGHResolvedRemote

// defaultGHResolvedRemote reads remote.<name>.gh-resolved = base from the
// local git config, which is where `gh repo set-default` records its choice.
// gh may also write other values (a "owner/repo" string for a remote that is
// not itself the base); only "base" names a remote wt can fetch from.
func defaultGHResolvedRemote() string {
	out, err := exec.Command("git", "config", "--local", "--null", "--get-regexp", `^remote\..*\.gh-resolved$`).Output()
	if err != nil {
		return ""
	}
	return parseGHResolvedRemote(string(out))
}

// parseGHResolvedRemote extracts the remote name from `git config --null
// --get-regexp` output for remote.*.gh-resolved keys.
func parseGHResolvedRemote(output string) string {
	for _, record := range strings.Split(output, "\x00") {
		key, value, ok := strings.Cut(record, "\n")
		if !ok || strings.TrimSpace(value) != "base" {
			continue
		}
		// Remote names may contain dots, so trim the fixed prefix and suffix
		// rather than splitting on ".".
		name := strings.TrimSuffix(strings.TrimPrefix(key, "remote."), ".gh-resolved")
		if name != "" && name != key {
			return name
		}
	}
	return ""
}

// currentRemote returns the remote to use: --remote if given, otherwise the
// configured value.
func currentRemote() string {
	if remoteFlag != "" {
		return remoteFlag
	}
	return gitRemote
}

// currentRemoteSource names where currentRemote's value came from.
func currentRemoteSource() string {
	if remoteFlag != "" {
		return "flag: --remote"
	}
	return configSources.Remote
}

// remoteURL returns the URL of the named remote.
func remoteURL(remote string) (string, error) {
	out, err := exec.Command("git", "remote", "get-url", remote).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// requireRemote fails with an actionable message when the remote does not exist.
func requireRemote(remote string) error {
	if _, err := remoteURL(remote); err != nil {
		return fmt.Errorf("git remote %q not found (from %s); see 'git remote -v', or choose another with --remote or 'git config wt.remote <name>'",
			remote, currentRemoteSource())
	}
	return nil
}

// remoteNames lists the repository's remotes.
func remoteNames() []string {
	out, err := exec.Command("git", "remote").Output()
	if err != nil {
		return nil
	}
	var names []string
	for _, line := range strings.Split(string(out), "\n") {
		if name := strings.TrimSpace(line); name != "" {
			names = append(names, name)
		}
	}
	return names
}

// branchRemote returns the remote a local branch tracks (branch.<name>.remote),
// falling back to the configured remote.
//
// Used where the question is about *your* branch rather than the base
// repository — is it still on the remote, what does its CI say. In a fork
// workflow those branches live on your fork, not on the remote PRs target, so
// asking the configured remote would report every one of them as deleted.
func branchRemote(branch string) string {
	out, err := exec.Command("git", "config", "--get", "branch."+branch+".remote").Output()
	if err == nil {
		// "." means the branch tracks another local branch: no remote to ask.
		if r := strings.TrimSpace(string(out)); r != "" && r != "." {
			return r
		}
	}
	return currentRemote()
}

// forgeRepoArg returns the value for gh's and glab's --repo flag (and GH_REPO)
// that names the repository behind a remote, or "" when its URL does not
// parse — in which case the CLI's own repository resolution applies.
//
// Passing it explicitly keeps the lookup and the fetch on the same repository:
// without it gh picks its own default (e.g. "upstream" over "origin"), so
// `wt pr 123` could read PR #123 from one repository and fetch from another.
func forgeRepoArg(remote string, remoteType RemoteType) string {
	u, err := remoteURL(remote)
	if err != nil {
		return ""
	}
	return forgeRepoArgFromURL(u, remoteType)
}

func forgeRepoArgFromURL(u string, remoteType RemoteType) string {
	info, ok := parseRemoteURL(u)
	if !ok {
		return ""
	}
	return forgeRepoArgFromRepo(info, remoteType)
}

func forgeRepoArgFromRepo(info repoInfo, remoteType RemoteType) string {
	if info.Host == "" || info.Owner == "" || info.Name == "" {
		return ""
	}
	switch remoteType {
	case RemoteGitHub:
		// gh: [HOST/]OWNER/REPO
		return fmt.Sprintf("%s/%s/%s", info.Host, info.Owner, info.Name)
	case RemoteGitLab:
		// glab accepts a full URL, which carries the host (self-managed
		// instances) and nested groups.
		return fmt.Sprintf("https://%s/%s/%s", info.Host, info.Owner, info.Name)
	default:
		return ""
	}
}

// withRepoArg appends --repo <repo> to args when repo is known.
func withRepoArg(args []string, repo string) []string {
	if repo == "" {
		return args
	}
	return append(args, "--repo", repo)
}
