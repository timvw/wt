package cmd

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFindWorktreeForRemoval(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "repo")
	featPath := filepath.Join(dir, "wt", "feat-dir")
	detPath := filepath.Join(dir, "wt", "copilot-abc")
	entries := []worktreeListEntry{
		{Path: mainPath, HEAD: "1111111111111111111111111111111111111111", Branch: "main"},
		{Path: featPath, HEAD: "2222222222222222222222222222222222222222", Branch: "feature-x"},
		{Path: detPath, HEAD: "901ab978af96f4fb3c8b18d3d473194f68f587f0", Detached: true},
	}

	tests := []struct {
		name         string
		arg          string
		wantPath     string
		wantBranch   string
		wantByBranch bool
		wantErr      string
	}{
		{name: "branch", arg: "feature-x", wantPath: featPath, wantBranch: "feature-x", wantByBranch: true},
		{name: "branch worktree by path", arg: featPath, wantPath: featPath, wantBranch: "feature-x"},
		{name: "branch worktree by dir name is not matched", arg: "feat-dir", wantErr: "no worktree found"},
		{name: "branch worktree by sha is not matched", arg: "2222222", wantErr: "no worktree found"},
		{name: "detached by path", arg: detPath, wantPath: detPath},
		{name: "detached by dir name", arg: "copilot-abc", wantPath: detPath},
		{name: "detached by 7-char sha", arg: "901ab97", wantPath: detPath},
		{name: "detached by full sha", arg: "901ab978af96f4fb3c8b18d3d473194f68f587f0", wantPath: detPath},
		{name: "sha prefix shorter than 7", arg: "901ab9", wantErr: "no worktree found"},
		{name: "main worktree by path is refused", arg: mainPath, wantErr: "no worktree found"},
		{name: "unknown", arg: "nope", wantErr: "no worktree found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := findWorktreeForRemoval(entries, tt.arg, false)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.Path != tt.wantPath || got.Branch != tt.wantBranch || got.ByBranch != tt.wantByBranch {
				t.Fatalf("got %+v, want path=%q branch=%q byBranch=%v", got, tt.wantPath, tt.wantBranch, tt.wantByBranch)
			}
		})
	}
}

func TestFindWorktreeForRemovalAmbiguousDirName(t *testing.T) {
	entries := []worktreeListEntry{
		{Path: "/r", Branch: "main"},
		{Path: "/a/x", HEAD: "aaaaaaaaaa", Detached: true},
		{Path: "/b/x", HEAD: "bbbbbbbbbb", Detached: true},
	}
	if _, err := findWorktreeForRemoval(entries, "x", false); err == nil || !strings.Contains(err.Error(), "multiple") {
		t.Fatalf("err = %v, want ambiguity error", err)
	}
}

func TestRemoveSelectionItemsIncludesDetached(t *testing.T) {
	entries := []worktreeListEntry{
		{Path: "/r", Branch: "main"},
		{Path: "/wt/feature-x", Branch: "feature-x"},
		{Path: "/wt/copilot-abc", HEAD: "901ab978af96f4fb3c8b18d3d473194f68f587f0", Detached: true},
	}
	labels, targets := removeSelectionItems(entries)
	want := []string{"feature-x", "copilot-abc (detached HEAD 901ab97)"}
	if strings.Join(labels, "|") != strings.Join(want, "|") {
		t.Fatalf("labels = %q, want %q", labels, want)
	}
	if !targets[0].ByBranch || targets[1].ByBranch || !targets[1].Detached || targets[1].Path != "/wt/copilot-abc" {
		t.Fatalf("targets = %+v", targets)
	}
}

// detachedRemoveFixture sets up a repository, an isolated wt environment and
// the wt binary for the detached-worktree e2e tests.
func detachedRemoveFixture(t *testing.T) (repoDir, worktreeRoot, wtBinary string, env []string) {
	t.Helper()
	// Resolve symlinks (macOS /var -> /private/var) so paths match git's output.
	tmpDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repoDir = filepath.Join(tmpDir, "test-repo")
	worktreeRoot = filepath.Join(tmpDir, "worktrees")
	home := filepath.Join(tmpDir, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	setupTestRepo(t, repoDir)
	wtBinary = buildWtBinary(t, tmpDir)
	env = append(os.Environ(),
		"WORKTREE_ROOT="+worktreeRoot,
		"HOME="+home,
		"WT_CONFIG="+filepath.Join(home, "wt.toml"),
	)
	return repoDir, worktreeRoot, wtBinary, env
}

func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

func runWt(t *testing.T, wtBinary, dir string, env []string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(wtBinary, args...)
	cmd.Dir = dir
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// TestRemoveDetachedWorktree reproduces issue #174 end to end: a worktree
// created with `git worktree add --detach` must be removable by `wt remove`,
// addressed by its path, its directory name, or its short commit, and the
// exact target is printed first.
func TestRemoveDetachedWorktree(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping detached remove test in short mode")
	}
	repoDir, worktreeRoot, wtBinary, env := detachedRemoveFixture(t)
	sha := gitOutput(t, repoDir, "rev-parse", "--short=7", "HEAD")

	for _, by := range []string{"path", "dir", "sha"} {
		wtPath := filepath.Join(worktreeRoot, "test-repo", "detached-"+by)
		runGitCommand(t, repoDir, "worktree", "add", "--detach", wtPath, sha)

		arg := wtPath
		switch by {
		case "dir":
			arg = filepath.Base(wtPath)
		case "sha":
			arg = sha
		}

		output, err := runWt(t, wtBinary, repoDir, env, "remove", arg)
		if err != nil {
			t.Fatalf("wt remove %s (by %s): %v\nOutput: %s", arg, by, err, output)
		}
		wantLine := "Removing " + wtPath + " (detached HEAD " + sha + ")"
		if !strings.Contains(output, wantLine) {
			t.Fatalf("output missing %q:\n%s", wantLine, output)
		}
		if _, err := os.Stat(wtPath); !os.IsNotExist(err) {
			t.Fatalf("worktree %s still exists after wt remove %s", wtPath, arg)
		}
	}
}

// TestRemoveDetachedWorktreeJSONHasNoExtraOutput checks that the "Removing"
// notice is not mixed into JSON output.
func TestRemoveDetachedWorktreeJSONHasNoExtraOutput(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping detached remove test in short mode")
	}
	repoDir, worktreeRoot, wtBinary, env := detachedRemoveFixture(t)
	wtPath := filepath.Join(worktreeRoot, "test-repo", "detached-json")
	runGitCommand(t, repoDir, "worktree", "add", "--detach", wtPath, "HEAD")

	cmd := exec.Command(wtBinary, "remove", "--format", "json", filepath.Base(wtPath))
	cmd.Dir = repoDir
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("wt remove --format json: %v\nOutput: %s", err, out)
	}
	var payload map[string]any
	if err := json.Unmarshal(out, &payload); err != nil {
		t.Fatalf("stdout is not a single JSON document: %v\n%s", err, out)
	}
	if payload["ok"] != true {
		t.Fatalf("payload = %s", out)
	}
}

// TestRemoveDetachedWorktreeRefusesToLoseCommits checks that a detached
// worktree holding commits no ref points at is only removed with --force.
func TestRemoveDetachedWorktreeRefusesToLoseCommits(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping detached remove test in short mode")
	}
	repoDir, worktreeRoot, wtBinary, env := detachedRemoveFixture(t)
	wtPath := filepath.Join(worktreeRoot, "test-repo", "agent-work")
	runGitCommand(t, repoDir, "worktree", "add", "--detach", wtPath, "HEAD")
	runGitCommand(t, wtPath, "commit", "--allow-empty", "-m", "agent change one")
	runGitCommand(t, wtPath, "commit", "--allow-empty", "-m", "agent change two")
	head := gitOutput(t, wtPath, "rev-parse", "--short=7", "HEAD")
	first := gitOutput(t, wtPath, "rev-parse", "--short=7", "HEAD~1")

	output, err := runWt(t, wtBinary, repoDir, env, "remove", "agent-work")
	if err == nil {
		t.Fatalf("expected wt remove to refuse, got success:\n%s", output)
	}
	for _, want := range []string{
		head + " agent change two",
		first + " agent change one",
		"git branch <name> " + head,
		"--force",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("refusal missing %q:\n%s", want, output)
		}
	}
	if _, err := os.Stat(wtPath); err != nil {
		t.Fatalf("worktree was removed despite refusal: %v", err)
	}

	output, err = runWt(t, wtBinary, repoDir, env, "remove", "--force", "agent-work")
	if err != nil {
		t.Fatalf("wt remove --force: %v\nOutput: %s", err, output)
	}
	if _, err := os.Stat(wtPath); !os.IsNotExist(err) {
		t.Fatalf("worktree still exists after --force")
	}
}

// TestRemoveDetachedWorktreeAllowsReferencedCommits checks that commits made
// in a detached worktree no longer block removal once a branch keeps them.
func TestRemoveDetachedWorktreeAllowsReferencedCommits(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping detached remove test in short mode")
	}
	repoDir, worktreeRoot, wtBinary, env := detachedRemoveFixture(t)
	wtPath := filepath.Join(worktreeRoot, "test-repo", "kept-work")
	runGitCommand(t, repoDir, "worktree", "add", "--detach", wtPath, "HEAD")
	runGitCommand(t, wtPath, "commit", "--allow-empty", "-m", "kept change")
	runGitCommand(t, repoDir, "branch", "keep", gitOutput(t, wtPath, "rev-parse", "HEAD"))

	if output, err := runWt(t, wtBinary, repoDir, env, "remove", "kept-work"); err != nil {
		t.Fatalf("wt remove: %v\nOutput: %s", err, output)
	}
}
