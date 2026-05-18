package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

var binaryPath string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "ac-test-bin-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "tempdir: %v\n", err)
		os.Exit(1)
	}
	binaryPath = filepath.Join(dir, "ac")
	cmd := exec.Command("go", "build", "-o", binaryPath, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "build: %v: %s\n", err, out)
		os.RemoveAll(dir)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type repo struct {
	t   *testing.T
	dir string
}

func newRepo(t *testing.T) *repo {
	t.Helper()
	r := &repo{t: t, dir: t.TempDir()}
	r.runGit("init", "-q", "-b", "main")
	r.runGit("config", "user.email", "test@example.com")
	r.runGit("config", "user.name", "Test User")
	r.runGit("config", "commit.gpgsign", "false")
	return r
}

func (r *repo) runGit(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = r.dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimRight(string(out), "\n")
}

func (r *repo) write(name, content string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, name), []byte(content), 0644); err != nil {
		r.t.Fatalf("write %s: %v", name, err)
	}
}

func (r *repo) read(name string) string {
	r.t.Helper()
	data, err := os.ReadFile(filepath.Join(r.dir, name))
	if err != nil {
		r.t.Fatalf("read %s: %v", name, err)
	}
	return string(data)
}

func (r *repo) commit(message string) {
	r.t.Helper()
	r.runGit("add", "-A")
	r.runGit("commit", "-q", "-m", message)
}

type acResult struct {
	stdout   string
	stderr   string
	exitCode int
}

func (r *repo) ac(args ...string) acResult {
	return r.acEnv(nil, args...)
}

func (r *repo) acEnv(env []string, args ...string) acResult {
	r.t.Helper()
	cmd := exec.Command(binaryPath, args...)
	cmd.Dir = r.dir
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	var so, se bytes.Buffer
	cmd.Stdout = &so
	cmd.Stderr = &se
	err := cmd.Run()
	res := acResult{stdout: so.String(), stderr: se.String()}
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			res.exitCode = ee.ExitCode()
		} else {
			r.t.Fatalf("run ac: %v", err)
		}
	}
	return res
}

func (r *repo) commitMessages() []string {
	out := r.runGit("log", "--pretty=format:%s")
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

func (r *repo) fileAtRef(ref, file string) string {
	return r.runGit("show", ref+":"+file)
}

// setupExampleBranch creates the README example state:
//   main:    init
//   feature: commit B (file B) <- commit A (file A)  (HEAD at commit A)
func setupExampleBranch(r *repo) {
	r.write("README", "init\n")
	r.commit("init")

	r.runGit("checkout", "-q", "-b", "feature")

	r.write("B", "B initial\n")
	r.commit("commit B")

	r.write("A", "A initial\n")
	r.commit("commit A")
}

func TestAcAmendsLastCommitWhenFileMatches(t *testing.T) {
	r := newRepo(t)
	setupExampleBranch(r)

	r.write("A", "A initial\nextra A\n")

	res := r.ac()
	assert.Equal(t, 0, res.exitCode, "stderr=%s", res.stderr)
	assert.Equal(t, []string{"commit A", "commit B", "init"}, r.commitMessages())
	assert.Contains(t, r.fileAtRef("HEAD", "A"), "extra A")
	assert.Empty(t, r.runGit("status", "--porcelain"), "working tree should be clean")
}

func TestAcRefusesNthCommitWhenFileTouchedByLatest(t *testing.T) {
	r := newRepo(t)
	setupExampleBranch(r)

	r.write("A", "A initial\nextra A\n")
	headBefore := r.runGit("rev-parse", "HEAD")

	res := r.ac("-1")
	assert.NotEqual(t, 0, res.exitCode, "ac -1 should refuse")
	assert.Contains(t, res.stderr, "warning")
	assert.Equal(t, headBefore, r.runGit("rev-parse", "HEAD"), "HEAD should not move")
	assert.Contains(t, r.read("A"), "extra A", "working-tree change should remain")
}

func TestAcRefusesLastCommitWhenFileTouchedByPrior(t *testing.T) {
	r := newRepo(t)
	setupExampleBranch(r)

	r.write("B", "B initial\nextra B\n")
	headBefore := r.runGit("rev-parse", "HEAD")

	res := r.ac()
	assert.NotEqual(t, 0, res.exitCode, "ac should refuse")
	assert.Contains(t, res.stderr, "warning")
	assert.Equal(t, headBefore, r.runGit("rev-parse", "HEAD"), "HEAD should not move")
}

func TestAcAmendsNthCommitWhenFileMatches(t *testing.T) {
	r := newRepo(t)
	setupExampleBranch(r)

	r.write("B", "B initial\nextra B\n")

	res := r.ac("-1")
	assert.Equal(t, 0, res.exitCode, "stderr=%s", res.stderr)
	assert.Equal(t, []string{"commit A", "commit B", "init"}, r.commitMessages())
	assert.Contains(t, r.fileAtRef("HEAD~1", "B"), "extra B")
	assert.Equal(t, "A initial", r.fileAtRef("HEAD", "A"), "file A at HEAD should be unchanged")
	assert.Empty(t, r.runGit("status", "--porcelain"), "working tree should be clean")
}

func TestAcRefusesBaseBranchCommit(t *testing.T) {
	r := newRepo(t)
	setupExampleBranch(r)

	r.write("A", "A initial\nextra A\n")

	// Only 2 commits on feature; -2 would point at the init commit on main.
	res := r.ac("-2")
	assert.NotEqual(t, 0, res.exitCode, "ac -2 should refuse")
	assert.Contains(t, res.stderr, "warning")
	assert.Contains(t, res.stderr, "base branch")
}

func TestAcUsesAlreadyStagedChanges(t *testing.T) {
	r := newRepo(t)
	setupExampleBranch(r)

	r.write("A", "A initial\nextra A\n")
	r.runGit("add", "A")

	res := r.ac()
	assert.Equal(t, 0, res.exitCode, "stderr=%s", res.stderr)
	assert.Contains(t, r.fileAtRef("HEAD", "A"), "extra A")
}

func TestAcErrorsWhenNoChanges(t *testing.T) {
	r := newRepo(t)
	setupExampleBranch(r)

	res := r.ac()
	assert.NotEqual(t, 0, res.exitCode, "ac with no changes should error")
	assert.Contains(t, res.stderr, "no changes")
}

func TestAcPreservesAuthorAndDate(t *testing.T) {
	r := newRepo(t)
	setupExampleBranch(r)

	authorBefore := r.runGit("log", "-1", "--pretty=format:%an <%ae>", "HEAD~1")
	dateBefore := r.runGit("log", "-1", "--pretty=format:%aI", "HEAD~1")
	subjectBefore := r.runGit("log", "-1", "--pretty=format:%s", "HEAD~1")

	r.write("B", "B initial\nextra B\n")

	res := r.ac("-1")
	assert.Equal(t, 0, res.exitCode, "stderr=%s", res.stderr)
	assert.Equal(t, authorBefore, r.runGit("log", "-1", "--pretty=format:%an <%ae>", "HEAD~1"))
	assert.Equal(t, dateBefore, r.runGit("log", "-1", "--pretty=format:%aI", "HEAD~1"))
	assert.Equal(t, subjectBefore, r.runGit("log", "-1", "--pretty=format:%s", "HEAD~1"))
}

func TestParseArgs(t *testing.T) {
	cases := []struct {
		name     string
		args     []string
		wantAuto bool
		wantN    int
		wantErr  bool
	}{
		{"empty", nil, false, 0, false},
		{"zero", []string{"-0"}, false, 0, false},
		{"one", []string{"-1"}, false, 1, false},
		{"large", []string{"-42"}, false, 42, false},
		{"auto", []string{"auto"}, true, 0, false},
		{"too many", []string{"-1", "-2"}, false, 0, true},
		{"no dash", []string{"1"}, false, 0, true},
		{"bare dash", []string{"-"}, false, 0, true},
		{"non-int", []string{"-abc"}, false, 0, true},
		{"negative", []string{"--1"}, false, 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseArgs(tc.args)
			if tc.wantErr {
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, tc.wantAuto, got.auto)
			assert.Equal(t, tc.wantN, got.n)
		})
	}
}

// setupAutoBranch creates an init commit on main with files A, B, C, D, then
// a feature branch with two commits where each touches exactly one file:
//   main:    init (A, B, C, D)
//   feature: commit B (modifies B) -> commit A (modifies A)
// HEAD is at commit A. C and D exist as tracked files but are not touched
// by any feature-branch commit.
func setupAutoBranch(r *repo) {
	r.write("A", "A v1\n")
	r.write("B", "B v1\n")
	r.write("C", "C v1\n")
	r.write("D", "D v1\n")
	r.commit("init")

	r.runGit("checkout", "-q", "-b", "feature")

	r.write("B", "B v1\nB v2\n")
	r.commit("commit B")

	r.write("A", "A v1\nA v2\n")
	r.commit("commit A")
}

func TestAcAutoAmendsEachFileIntoItsCommit(t *testing.T) {
	r := newRepo(t)
	setupAutoBranch(r)

	r.write("A", "A v1\nA v2\nextra A\n")
	r.write("B", "B v1\nB v2\nextra B\n")

	res := r.ac("auto")
	assert.Equal(t, 0, res.exitCode, "stderr=%s", res.stderr)
	assert.Equal(t, []string{"commit A", "commit B", "init"}, r.commitMessages())
	assert.Contains(t, r.fileAtRef("HEAD", "A"), "extra A")
	assert.Contains(t, r.fileAtRef("HEAD~1", "B"), "extra B")
	assert.Empty(t, r.runGit("status", "--porcelain"), "working tree should be clean")
}

func TestAcAutoAmendsOnlyHeadTarget(t *testing.T) {
	r := newRepo(t)
	setupAutoBranch(r)

	r.write("A", "A v1\nA v2\nextra A\n")

	res := r.ac("auto")
	assert.Equal(t, 0, res.exitCode, "stderr=%s", res.stderr)
	assert.Equal(t, []string{"commit A", "commit B", "init"}, r.commitMessages())
	assert.Contains(t, r.fileAtRef("HEAD", "A"), "extra A")
	assert.Equal(t, "B v1\nB v2", r.fileAtRef("HEAD~1", "B"))
}

func TestAcAutoAmendsOlderTarget(t *testing.T) {
	r := newRepo(t)
	setupAutoBranch(r)

	r.write("B", "B v1\nB v2\nextra B\n")

	res := r.ac("auto")
	assert.Equal(t, 0, res.exitCode, "stderr=%s", res.stderr)
	assert.Equal(t, []string{"commit A", "commit B", "init"}, r.commitMessages())
	assert.Contains(t, r.fileAtRef("HEAD~1", "B"), "extra B")
	assert.Equal(t, "A v1\nA v2", r.fileAtRef("HEAD", "A"))
}

func TestAcAutoMixedAmendsAndWarnings(t *testing.T) {
	r := newRepo(t)
	setupAutoBranch(r)

	r.write("A", "A v1\nA v2\nextra A\n")
	r.write("B", "B v1\nB v2\nextra B\n")
	r.write("C", "C v1\nextra C\n")
	r.write("D", "D v1\nextra D\n")

	res := r.ac("auto")
	assert.Equal(t, exitWarning, res.exitCode, "stderr=%s", res.stderr)
	assert.Contains(t, res.stderr, `"C"`)
	assert.Contains(t, res.stderr, `"D"`)
	assert.Equal(t, []string{"commit A", "commit B", "init"}, r.commitMessages())
	assert.Contains(t, r.fileAtRef("HEAD", "A"), "extra A")
	assert.Contains(t, r.fileAtRef("HEAD~1", "B"), "extra B")
	assert.Contains(t, r.read("C"), "extra C", "C should still be modified in working tree")
	assert.Contains(t, r.read("D"), "extra D", "D should still be modified in working tree")
	assert.Equal(t, "C v1", r.fileAtRef("HEAD", "C"))
	assert.Equal(t, "D v1", r.fileAtRef("HEAD", "D"))
}

func TestAcAutoWarnsForFileOnlyOnBase(t *testing.T) {
	r := newRepo(t)
	setupAutoBranch(r)

	r.write("C", "C v1\nextra C\n")

	headBefore := r.runGit("rev-parse", "HEAD")
	res := r.ac("auto")
	assert.Equal(t, exitWarning, res.exitCode, "stderr=%s", res.stderr)
	assert.Contains(t, res.stderr, `"C"`)
	assert.Equal(t, headBefore, r.runGit("rev-parse", "HEAD"), "HEAD should not move")
	assert.Contains(t, r.read("C"), "extra C")
}

func TestAcAutoWarnsForFileTouchedByMultipleBranchCommits(t *testing.T) {
	r := newRepo(t)
	r.write("README", "init\n")
	r.commit("init")
	r.runGit("checkout", "-q", "-b", "feature")

	r.write("X", "X v1\n")
	r.commit("first X")

	r.write("X", "X v1\nX v2\n")
	r.commit("second X")

	r.write("X", "X v1\nX v2\nextra X\n")

	headBefore := r.runGit("rev-parse", "HEAD")
	res := r.ac("auto")
	assert.Equal(t, exitWarning, res.exitCode, "stderr=%s", res.stderr)
	assert.Contains(t, res.stderr, `"X"`)
	assert.Contains(t, res.stderr, "multiple")
	assert.Equal(t, headBefore, r.runGit("rev-parse", "HEAD"), "HEAD should not move")
}

func TestAcAutoErrorsWhenNoChanges(t *testing.T) {
	r := newRepo(t)
	setupAutoBranch(r)

	res := r.ac("auto")
	assert.NotEqual(t, 0, res.exitCode, "ac auto with no changes should error")
	assert.Contains(t, res.stderr, "no changes")
}

// TestAcAutoRespectsAcBase verifies that the AC_BASE env var lets the user
// override the auto-detected base branch. Without override, `main` would be
// used and the "init" commit would be on the base. With AC_BASE=alt-base
// (which points at the older "commit B"), `commit B`'s amend target shifts
// to be considered base, leaving only `commit A` as a branch commit.
func TestAcAutoRespectsAcBase(t *testing.T) {
	r := newRepo(t)
	setupAutoBranch(r)

	// Mark commit B as an alternate base.
	r.runGit("branch", "alt-base", "HEAD~1")

	// Modify B — which under default detection would target "commit B",
	// but with AC_BASE=alt-base, "commit B" is on the base branch and
	// no other commit touches B.
	r.write("B", "B v1\nB v2\nextra B\n")

	res := r.acEnv([]string{"AC_BASE=alt-base"}, "auto")
	assert.Equal(t, exitWarning, res.exitCode, "stderr=%s", res.stderr)
	assert.Contains(t, res.stderr, `"B"`)
	assert.Contains(t, res.stderr, "no previous commit on this branch")
}

func TestAcAutoPreservesAuthorAndDate(t *testing.T) {
	r := newRepo(t)
	setupAutoBranch(r)

	authorBefore := r.runGit("log", "-1", "--pretty=format:%an <%ae>", "HEAD~1")
	dateBefore := r.runGit("log", "-1", "--pretty=format:%aI", "HEAD~1")

	r.write("B", "B v1\nB v2\nextra B\n")

	res := r.ac("auto")
	assert.Equal(t, 0, res.exitCode, "stderr=%s", res.stderr)
	assert.Equal(t, authorBefore, r.runGit("log", "-1", "--pretty=format:%an <%ae>", "HEAD~1"))
	assert.Equal(t, dateBefore, r.runGit("log", "-1", "--pretty=format:%aI", "HEAD~1"))
}

// advanceMainAndRebase pushes a new commit onto main and rebases the current
// branch onto it. The rebase replays the branch commits onto a new base, so
// every branch commit gets a fresh hash even though it touches the same files.
// This simulates the common "main moved, I rebased my feature branch" flow,
// after which ac must still locate amend targets by file rather than by a
// remembered SHA.
func advanceMainAndRebase(r *repo) {
	r.t.Helper()
	current := r.runGit("rev-parse", "--abbrev-ref", "HEAD")

	r.runGit("checkout", "-q", "main")
	r.write("M", "M v1\n")
	r.commit("main advance")

	r.runGit("checkout", "-q", current)
	r.runGit("rebase", "-q", "main")
}

func TestAcAmendsLastCommitAfterRebase(t *testing.T) {
	r := newRepo(t)
	setupExampleBranch(r)
	advanceMainAndRebase(r)

	r.write("A", "A initial\nextra A\n")

	res := r.ac()
	assert.Equal(t, 0, res.exitCode, "stderr=%s", res.stderr)
	assert.Equal(t, []string{"commit A", "commit B", "main advance", "init"}, r.commitMessages())
	assert.Contains(t, r.fileAtRef("HEAD", "A"), "extra A")
	assert.Empty(t, r.runGit("status", "--porcelain"), "working tree should be clean")
}

func TestAcAmendsNthCommitAfterRebase(t *testing.T) {
	r := newRepo(t)
	setupExampleBranch(r)
	advanceMainAndRebase(r)

	r.write("B", "B initial\nextra B\n")

	res := r.ac("-1")
	assert.Equal(t, 0, res.exitCode, "stderr=%s", res.stderr)
	assert.Equal(t, []string{"commit A", "commit B", "main advance", "init"}, r.commitMessages())
	assert.Contains(t, r.fileAtRef("HEAD~1", "B"), "extra B")
	assert.Equal(t, "A initial", r.fileAtRef("HEAD", "A"), "file A at HEAD should be unchanged")
	assert.Empty(t, r.runGit("status", "--porcelain"), "working tree should be clean")
}

func TestAcAutoAmendsAfterRebase(t *testing.T) {
	r := newRepo(t)
	setupAutoBranch(r)
	advanceMainAndRebase(r)

	r.write("A", "A v1\nA v2\nextra A\n")
	r.write("B", "B v1\nB v2\nextra B\n")

	res := r.ac("auto")
	assert.Equal(t, 0, res.exitCode, "stderr=%s", res.stderr)
	assert.Equal(t, []string{"commit A", "commit B", "main advance", "init"}, r.commitMessages())
	assert.Contains(t, r.fileAtRef("HEAD", "A"), "extra A")
	assert.Contains(t, r.fileAtRef("HEAD~1", "B"), "extra B")
	assert.Empty(t, r.runGit("status", "--porcelain"), "working tree should be clean")
}
