package cmd

import (
	"fmt"
	"net/url"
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

// branchUpstream returns the remote and remote branch name a local branch
// tracks (branch.<name>.remote and branch.<name>.merge). Without tracking
// configuration it is the configured remote and the local branch name.
func branchUpstream(branch string) (remote, remoteBranch string) {
	remote = branchRemote(branch)
	remoteBranch = branch
	out, err := exec.Command("git", "config", "--get", "branch."+branch+".merge").Output()
	if err == nil {
		if merge := strings.TrimSpace(string(out)); strings.HasPrefix(merge, "refs/heads/") {
			remoteBranch = strings.TrimPrefix(merge, "refs/heads/")
		}
	}
	return remote, remoteBranch
}

// forgeRemote is what gh/glab need to know about the repository behind a
// remote: its coordinates, with any SSH host alias resolved, and the URL it
// was derived from.
type forgeRemote struct {
	repoInfo
	url string
}

// sshHostnameFn resolves an SSH host alias to the real host name. A variable so
// tests can stub it.
var sshHostnameFn = defaultSSHHostname

// defaultSSHHostname asks ssh how it would resolve the host (`ssh -G` prints the
// effective configuration without connecting). This is how a remote such as
// git@github-work:org/repo.git — an alias for a second GitHub account — is
// turned back into github.com, which is the host gh and glab know about.
func defaultSSHHostname(alias string) string {
	out, err := exec.Command("ssh", "-G", alias).Output()
	if err != nil {
		return alias
	}
	for _, line := range strings.Split(string(out), "\n") {
		if v, ok := strings.CutPrefix(line, "hostname "); ok {
			if v = strings.TrimSpace(v); v != "" {
				return v
			}
		}
	}
	return alias
}

// isSSHURL reports whether a remote URL is reached over SSH: ssh:// or the
// scp-like user@host:path form.
func isSSHURL(u string) bool {
	if strings.Contains(u, "://") {
		return strings.HasPrefix(u, "ssh://") || strings.HasPrefix(u, "git+ssh://") || strings.HasPrefix(u, "ssh+git://")
	}
	return true // scp-like; parseRemoteURL rejects local paths
}

// resolveForgeRemote returns the forge coordinates of a remote.
func resolveForgeRemote(remote string) (forgeRemote, bool) {
	u, err := remoteURL(remote)
	if err != nil {
		return forgeRemote{}, false
	}
	return forgeRemoteFromURL(u)
}

func forgeRemoteFromURL(u string) (forgeRemote, bool) {
	info, ok := parseRemoteURL(u)
	if !ok {
		return forgeRemote{}, false
	}
	if isSSHURL(u) {
		info.Host = sshHostnameFn(info.Host)
	}
	return forgeRemote{repoInfo: info, url: u}, true
}

// forgeRepoArg returns the value for gh's and glab's --repo flag that names the
// repository behind a remote, or "" when its URL does not parse — in which case
// the CLI's own repository resolution applies.
//
// Passing it explicitly keeps the lookup and the fetch on the same repository:
// without it gh picks its own default (e.g. "upstream" over "origin"), so
// `wt pr 123` could read PR #123 from one repository and fetch from another.
func forgeRepoArg(remote string, remoteType RemoteType) string {
	fr, ok := resolveForgeRemote(remote)
	if !ok {
		return ""
	}
	return forgeRepoArgFromRemote(fr, remoteType)
}

func forgeRepoArgFromRemote(fr forgeRemote, remoteType RemoteType) string {
	if fr.Host == "" || fr.Owner == "" || fr.Name == "" {
		return ""
	}
	switch remoteType {
	case RemoteGitHub:
		// gh: [HOST/]OWNER/REPO
		return fmt.Sprintf("%s/%s/%s", fr.Host, fr.Owner, fr.Name)
	case RemoteGitLab:
		// glab accepts a full URL, which carries the host (self-managed
		// instances) and nested groups. An HTTP(S) remote is used as is,
		// minus credentials and ".git", so a non-default port survives; an SSH
		// port is not the web port, so SSH remotes get a plain https URL.
		if parsed, err := url.Parse(fr.url); err == nil && (parsed.Scheme == "https" || parsed.Scheme == "http") {
			parsed.User = nil
			parsed.Path = strings.TrimSuffix(strings.TrimSuffix(parsed.Path, "/"), ".git")
			parsed.RawQuery, parsed.Fragment = "", ""
			return parsed.String()
		}
		return fmt.Sprintf("https://%s/%s/%s", fr.Host, fr.Owner, fr.Name)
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
