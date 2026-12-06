package main

// The commit gate judges the repository the COMMIT targets. It used to judge
// $CLAUDE_PROJECT_DIR whatever the command said, so a worktree commit was
// refused over another checkout's edits, and `git -C <dir> commit` - which the
// old substring test did not see - became the way round it.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gate runs hooks/kb-fresh-gate.sh as Claude Code would: project dir in the
// environment, the Bash command and the shell's cwd in the payload. It reports
// whether the hook denied.
func gate(t *testing.T, project, cwd, command string, extraEnv ...string) (bool, string) {
	t.Helper()
	jq, err := exec.LookPath("jq")
	if err != nil {
		t.Skip("needs jq")
	}
	hook, err := filepath.Abs("../../hooks/kb-fresh-gate.sh")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	for _, link := range []struct{ src, name string }{{jq, "jq"}, {kbBin, "kb"}} {
		if err := os.Symlink(link.src, filepath.Join(bin, link.name)); err != nil {
			t.Fatal(err)
		}
	}
	payload, _ := json.Marshal(map[string]any{
		"cwd":        cwd,
		"tool_input": map[string]string{"command": command},
	})
	// /bin/bash on purpose: it is bash 3.2 on macOS, which is what runs the
	// hook there, and the oldest shell it has to survive.
	cmd := exec.Command("/bin/bash", hook)
	cmd.Env = append(os.Environ(), "CLAUDE_PROJECT_DIR="+project,
		"PATH="+bin+":/usr/bin:/bin", "KB_COMPILE_OK=")
	cmd.Env = append(cmd.Env, extraEnv...)
	cmd.Stdin = strings.NewReader(string(payload))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("hook exited %v: %s", err, out)
	}
	return strings.Contains(string(out), `"permissionDecision": "deny"`), string(out)
}

// worktree adds a linked worktree of r, which starts as fresh as r's HEAD.
func (r *fixtureRepo) worktree() string {
	r.t.Helper()
	wt := filepath.Join(r.t.TempDir(), "wt")
	r.git("worktree", "add", "-q", "--detach", wt)
	return wt
}

func staleAt(t *testing.T, dir string) {
	t.Helper()
	p := filepath.Join(dir, "app/api/handler.py")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, append(b, []byte("\n# changed\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestGateJudgesTheWorktreeBeingCommitted(t *testing.T) {
	r := newRepo(t)
	wt := r.worktree()
	staleAt(t, r.dir) // someone else's edit, in the checkout the session started in

	for _, c := range []string{
		"cd " + wt + " && git commit -m x",
		"git -C " + wt + " commit -m x",
		"cd " + wt + "; git add -A; git commit -m x",
	} {
		if denied, out := gate(t, r.dir, r.dir, c); denied {
			t.Errorf("%q was judged against the project dir, not the worktree:\n%s", c, out)
		}
	}
	// A relative cd resolves against the shell's cwd, not the project dir.
	if denied, out := gate(t, r.dir, filepath.Dir(wt), "cd wt && git commit -m x"); denied {
		t.Errorf("relative cd was not resolved against the payload cwd:\n%s", out)
	}
	// The shell is already in the worktree: Claude Code's cd persists between calls.
	if denied, out := gate(t, r.dir, wt, "git commit -m x"); denied {
		t.Errorf("a commit from a shell already in the worktree was judged elsewhere:\n%s", out)
	}
}

func TestGateCatchesAStaleWorktreeHoweverTheCommitIsSpelled(t *testing.T) {
	r := newRepo(t)
	wt := r.worktree()
	staleAt(t, wt)

	for _, c := range []string{
		"cd " + wt + " && git commit -m x",
		// The spelling that skipped the old gate entirely.
		"git -C " + wt + " commit -m x",
		"git -c user.name=x -C " + wt + " commit -qm x",
	} {
		denied, out := gate(t, r.dir, r.dir, c)
		if !denied {
			t.Errorf("%q let a stale worktree commit through", c)
		}
		real, _ := filepath.EvalSymlinks(wt) // macOS temp dirs live under /private
		mustContain(t, out, "In "+real, "the denial names which checkout is stale")
	}
}

func TestGateStillDeniesAPlainCommitInAStaleProject(t *testing.T) {
	r := newRepo(t)
	staleAt(t, r.dir)
	if denied, _ := gate(t, r.dir, r.dir, "git commit -m x"); !denied {
		t.Fatal("a stale KB in the project dir no longer blocks git commit")
	}
	// No cwd in the payload: the old behaviour, the project dir.
	if denied, _ := gate(t, r.dir, "", "git commit -m x"); !denied {
		t.Fatal("without a payload cwd the project dir must still be judged")
	}
}

func TestGateSkipsHeredocMessageBodies(t *testing.T) {
	r := newRepo(t)
	wt := r.worktree()
	staleAt(t, r.dir)
	msg := "cd " + wt + " && git commit -F - <<'EOF'\n" +
		"Don't commit this; it's a message & it mentions git commit\n" +
		"EOF\n"
	if denied, out := gate(t, r.dir, r.dir, msg); denied {
		t.Errorf("a heredoc message body was parsed as commands:\n%s", out)
	}
	// ...but a commit chained after the terminator is still seen.
	chained := msg + "git -C " + r.dir + " commit -m y"
	if denied, _ := gate(t, r.dir, r.dir, chained); !denied {
		t.Error("a commit after the heredoc terminator escaped the gate")
	}
}

func TestGateHonoursTheHatchOnlyOnTheCommitsOwnLine(t *testing.T) {
	r := newRepo(t)
	staleAt(t, r.dir)
	if denied, out := gate(t, r.dir, r.dir, "KB_COMPILE_OK=1 git commit -m revert"); denied {
		t.Errorf("the advertised hatch is ignored by the hook:\n%s", out)
	}
	// Set for a different command on the same line, it waives nothing.
	if denied, _ := gate(t, r.dir, r.dir, "KB_COMPILE_OK=1 true && git commit -m x"); !denied {
		t.Error("a hatch on another command waived this commit")
	}
}

func TestGateJudgesBothDirsWhenItCannotParse(t *testing.T) {
	r := newRepo(t)
	wt := r.worktree()
	staleAt(t, r.dir)
	// Unbalanced quote: the parser cannot say where this commits, so it must
	// not let the project dir off.
	if denied, _ := gate(t, r.dir, wt, `git commit -m "unbalanced`); !denied {
		t.Error("an unparseable commit was waved through")
	}
}

func TestGateIgnoresCommandsThatAreNotCommits(t *testing.T) {
	r := newRepo(t)
	staleAt(t, r.dir)
	for _, c := range []string{"git status", "git log --grep commit", "echo git commit is blocked"} {
		denied, _ := gate(t, r.dir, r.dir, c)
		if c == "echo git commit is blocked" {
			// The literal text is still matched, as before: a false denial
			// beats a gate that fails open (see arch-tasks).
			if !denied {
				t.Errorf("%q: the conservative fallback no longer fires", c)
			}
			continue
		}
		if denied {
			t.Errorf("%q was denied", c)
		}
	}
}
