package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
)

// errWarning signals a refusal that has already been reported on stderr.
var errWarning = errors.New("warning")

const (
	exitSuccess    = 0
	exitError      = 1
	exitWarning    = 2
	exitUsageError = 64
)

type cmd struct {
	auto bool
	n    int
}

func main() {
	c, err := parseArgs(os.Args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "ac: %v\nusage: ac [-N | auto]\n", err)
		os.Exit(exitUsageError)
	}

	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "ac: %v\n", err)
		os.Exit(exitError)
	}

	g := &gitRunner{dir: cwd}
	var runErr error
	if c.auto {
		runErr = runAuto(g, os.Stderr)
	} else {
		runErr = run(g, c.n, os.Stderr)
	}
	if runErr != nil {
		if errors.Is(runErr, errWarning) {
			os.Exit(exitWarning)
		}
		fmt.Fprintf(os.Stderr, "ac: %v\n", runErr)
		os.Exit(exitError)
	}
}

func parseArgs(args []string) (cmd, error) {
	if len(args) == 0 {
		return cmd{}, nil
	}
	if len(args) > 1 {
		return cmd{}, fmt.Errorf("expected at most one argument, got %d", len(args))
	}
	a := args[0]
	if a == "auto" {
		return cmd{auto: true}, nil
	}
	if !strings.HasPrefix(a, "-") || len(a) < 2 {
		return cmd{}, fmt.Errorf("expected -N or 'auto', got %q", a)
	}
	n, err := strconv.Atoi(a[1:])
	if err != nil {
		return cmd{}, fmt.Errorf("invalid -N: %q is not an integer", a[1:])
	}
	if n < 0 {
		return cmd{}, fmt.Errorf("N must be non-negative, got %d", n)
	}
	return cmd{n: n}, nil
}

type gitRunner struct {
	dir string
}

func (g *gitRunner) git(args ...string) (string, error) {
	return g.gitEnv(nil, args...)
}

func (g *gitRunner) gitEnv(extraEnv []string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = g.dir
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			if ee, ok := err.(*exec.ExitError); ok {
				msg = fmt.Sprintf("exit %d", ee.ExitCode())
			} else {
				msg = err.Error()
			}
		}
		return strings.TrimRight(stdout.String(), "\n"),
			fmt.Errorf("git %s: %s", strings.Join(args, " "), msg)
	}
	return strings.TrimRight(stdout.String(), "\n"), nil
}

func run(g *gitRunner, n int, warn *os.File) error {
	base, err := detectBaseBranch(g)
	if err != nil {
		return err
	}

	commits, err := branchCommits(g, base)
	if err != nil {
		return err
	}
	if len(commits) == 0 {
		fmt.Fprintf(warn, "warning: current branch has no commits beyond base branch %q; nothing to amend\n", base)
		return errWarning
	}

	if n >= len(commits) {
		fmt.Fprintf(warn, "warning: commit at -%d is on the base branch %q; refusing to amend\n", n, base)
		return errWarning
	}
	target := commits[n]

	changed, err := changedFilesAgainstHead(g)
	if err != nil {
		return err
	}
	if len(changed) == 0 {
		return fmt.Errorf("no changes to amend")
	}
	changedSet := toSet(changed)

	for _, c := range commits {
		if c == target {
			continue
		}
		files, err := filesInCommit(g, c)
		if err != nil {
			return err
		}
		for _, f := range files {
			if changedSet[f] {
				fmt.Fprintf(warn, "warning: %q was also modified by commit %s on this branch; refusing to amend %s\n",
					f, shortSha(c), shortSha(target))
				return errWarning
			}
		}
	}

	if _, err := g.git("add", "-u"); err != nil {
		return fmt.Errorf("staging changes: %w", err)
	}

	staged, err := g.git("diff", "--cached", "--name-only")
	if err != nil {
		return err
	}
	if strings.TrimSpace(staged) == "" {
		return fmt.Errorf("no staged changes to amend after `git add -u`")
	}

	if n == 0 {
		if _, err := g.git("commit", "--amend", "--no-edit"); err != nil {
			return fmt.Errorf("amend: %w", err)
		}
		return nil
	}

	if _, err := g.git("commit", "--fixup=" + target); err != nil {
		return fmt.Errorf("create fixup commit: %w", err)
	}
	if _, err := g.gitEnv(
		[]string{"GIT_SEQUENCE_EDITOR=true", "GIT_EDITOR=true"},
		"rebase", "--interactive", "--autosquash", target+"^",
	); err != nil {
		// Try to recover so the user isn't stranded mid-rebase.
		_, _ = g.git("rebase", "--abort")
		return fmt.Errorf("rebase autosquash: %w", err)
	}
	return nil
}

// runAuto inspects each modified file, finds the unique branch commit that
// previously touched it, and amends each such commit with its file's changes.
// Files with no such commit, or that have been touched by more than one
// branch commit, are left untouched and a warning is logged.
func runAuto(g *gitRunner, warn *os.File) error {
	base, err := detectBaseBranch(g)
	if err != nil {
		return err
	}
	commits, err := branchCommits(g, base)
	if err != nil {
		return err
	}
	if len(commits) == 0 {
		fmt.Fprintf(warn, "warning: current branch has no commits beyond base branch %q; nothing to amend\n", base)
		return errWarning
	}

	changed, err := changedFilesAgainstHead(g)
	if err != nil {
		return err
	}
	if len(changed) == 0 {
		return fmt.Errorf("no changes to amend")
	}

	fileToCommits := map[string][]string{}
	for _, c := range commits {
		files, err := filesInCommit(g, c)
		if err != nil {
			return err
		}
		for _, f := range files {
			fileToCommits[f] = append(fileToCommits[f], c)
		}
	}

	targets := map[string][]string{}
	warned := false
	for _, f := range changed {
		cs := fileToCommits[f]
		switch len(cs) {
		case 0:
			fmt.Fprintf(warn, "warning: %q has no previous commit on this branch; skipping\n", f)
			warned = true
		case 1:
			targets[cs[0]] = append(targets[cs[0]], f)
		default:
			shorts := make([]string, 0, len(cs))
			for _, c := range cs {
				shorts = append(shorts, shortSha(c))
			}
			fmt.Fprintf(warn, "warning: %q was modified by multiple branch commits (%s); skipping\n",
				f, strings.Join(shorts, ", "))
			warned = true
		}
	}

	if len(targets) == 0 {
		return errWarning
	}

	// commits is newest-first; find the oldest target so we know how far
	// back the rebase needs to reach.
	var oldestTarget string
	for i := len(commits) - 1; i >= 0; i-- {
		if _, ok := targets[commits[i]]; ok {
			oldestTarget = commits[i]
			break
		}
	}

	if _, err := g.git("reset", "--quiet"); err != nil {
		return fmt.Errorf("git reset: %w", err)
	}

	type group struct {
		target string
		files  []string
	}
	var groups []group
	for i := len(commits) - 1; i >= 0; i-- {
		c := commits[i]
		if files, ok := targets[c]; ok {
			sort.Strings(files)
			groups = append(groups, group{c, files})
		}
	}

	for _, gp := range groups {
		addArgs := append([]string{"add", "-u", "--"}, gp.files...)
		if _, err := g.git(addArgs...); err != nil {
			return fmt.Errorf("staging files for %s: %w", shortSha(gp.target), err)
		}
		staged, err := g.git("diff", "--cached", "--name-only")
		if err != nil {
			return err
		}
		if strings.TrimSpace(staged) == "" {
			return fmt.Errorf("no staged changes for fixup target %s", shortSha(gp.target))
		}
		if _, err := g.git("commit", "--fixup="+gp.target); err != nil {
			return fmt.Errorf("create fixup for %s: %w", shortSha(gp.target), err)
		}
	}

	if _, err := g.gitEnv(
		[]string{"GIT_SEQUENCE_EDITOR=true", "GIT_EDITOR=true"},
		"rebase", "--interactive", "--autosquash", "--autostash", oldestTarget+"^",
	); err != nil {
		_, _ = g.git("rebase", "--abort")
		return fmt.Errorf("rebase autosquash: %w", err)
	}

	if warned {
		return errWarning
	}
	return nil
}

func detectBaseBranch(g *gitRunner) (string, error) {
	if env := os.Getenv("AC_BASE"); env != "" {
		if _, err := g.git("rev-parse", "--verify", env); err != nil {
			return "", fmt.Errorf("AC_BASE=%q is not a valid ref: %w", env, err)
		}
		return env, nil
	}
	// Prefer the remote default branch — local main/master may be behind
	// the point where the feature branch was actually cut.
	if out, err := g.git("symbolic-ref", "--short", "refs/remotes/origin/HEAD"); err == nil && out != "" {
		return out, nil
	}
	for _, candidate := range []string{"main", "master"} {
		if _, err := g.git("rev-parse", "--verify", "refs/heads/"+candidate); err == nil {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("no main or master branch found in this repository (set AC_BASE to override)")
}

// branchCommits returns commits on the current branch beyond the merge-base
// with base, newest first.
func branchCommits(g *gitRunner, base string) ([]string, error) {
	mergeBase, err := g.git("merge-base", "HEAD", base)
	if err != nil {
		return nil, fmt.Errorf("HEAD and %q share no common ancestor; set AC_BASE to the branch you actually branched from (try `git merge-base HEAD %s` to debug): %w", base, base, err)
	}
	out, err := g.git("rev-list", mergeBase+"..HEAD")
	if err != nil {
		return nil, fmt.Errorf("rev-list: %w", err)
	}
	return splitLines(out), nil
}

func changedFilesAgainstHead(g *gitRunner) ([]string, error) {
	out, err := g.git("diff", "--no-renames", "--name-only", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("diff HEAD: %w", err)
	}
	return splitLines(out), nil
}

func filesInCommit(g *gitRunner, sha string) ([]string, error) {
	out, err := g.git("show", "--no-renames", "--name-only", "--pretty=format:", sha)
	if err != nil {
		return nil, fmt.Errorf("show %s: %w", sha, err)
	}
	return splitLines(out), nil
}

func splitLines(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func toSet(items []string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, it := range items {
		m[it] = true
	}
	return m
}

func shortSha(s string) string {
	if len(s) > 8 {
		return s[:8]
	}
	return s
}
