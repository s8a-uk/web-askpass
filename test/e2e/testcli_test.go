package e2e

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Each scenario of test/testcli wrapped by askpw.

const loginPrompt = `(?i)(username|password|otp code)[^\n]*:\s*$`

func runCLI(t *testing.T, scenario string, opts ...string) *proc {
	t.Helper()
	return start(t, opts, "python3", testcli, scenario)
}

// finishOK checks that the command and askpw both ended with 0 and the scenario printed RESULT OK.
func finishOK(t *testing.T, p *proc, b *browser) (state, string) {
	t.Helper()
	s := b.waitDone()
	code, out, _ := p.wait(15 * time.Second)
	if code != 0 || *s.Done != (doneState{0, "exit"}) || !strings.Contains(out, "RESULT OK") {
		t.Errorf("code %d, done %+v, out %q", code, s.Done, out)
	}
	return s, out
}

func prompts(asked []*waitingState) []string {
	var p []string
	for _, w := range asked {
		p = append(p, w.Prompt)
	}
	return p
}

// --- Work as is ---

func TestCLIRetry(t *testing.T) {
	t.Parallel()
	p := runCLI(t, "retry")
	b := openBrowser(t, p)
	asked := b.answers("0000", "1234")
	if asked[0].Prompt != "PIN:" || asked[1].Prompt != "PIN:" || asked[0].Count != 1 || asked[1].Count != 2 {
		t.Errorf("asked %+v %+v", asked[0], asked[1])
	}
	finishOK(t, p, b)
}

func TestCLISlowWithOutputBetweenPrompts(t *testing.T) {
	t.Parallel()
	p := runCLI(t, "slow")
	b := openBrowser(t, p)
	b.answers("pw")
	if mid := b.waitFor(func(s state) bool { return s.Waiting == nil }); mid.Done != nil {
		t.Error("done while processing")
	}
	if asked := b.answers("key2"); asked[0].Prompt != "Passphrase for second key:" {
		t.Errorf("prompt %q", asked[0].Prompt)
	}
	s, out := finishOK(t, p, b)
	if !strings.Contains(out, "secret-in-output") || strings.Contains(s.raw, "secret-in-output") {
		t.Error("output must go to stdout and not to the page")
	}
}

func TestCLIANSIPromptIsCleaned(t *testing.T) {
	t.Parallel()
	p := runCLI(t, "ansi")
	b := openBrowser(t, p)
	if asked := b.answers("pw"); asked[0].Prompt != "Password:" {
		t.Errorf("prompt %q", asked[0].Prompt)
	}
	finishOK(t, p, b)
}

func TestCLIMultilineShowsLastLineOnly(t *testing.T) {
	t.Parallel()
	p := runCLI(t, "multiline")
	b := openBrowser(t, p)
	if asked := b.answers("pw"); asked[0].Prompt != "Passphrase:" {
		t.Errorf("prompt %q", asked[0].Prompt)
	}
	if s, _ := finishOK(t, p, b); strings.Contains(s.raw, "0123ABCD") {
		t.Error("earlier lines on the page")
	}
}

func TestCLIStdinNoecho(t *testing.T) {
	t.Parallel()
	p := runCLI(t, "stdin-noecho")
	b := openBrowser(t, p)
	b.answers("pw")
	finishOK(t, p, b)
}

func TestCLIPromptOnStderr(t *testing.T) {
	t.Parallel()
	p := runCLI(t, "stderr")
	b := openBrowser(t, p)
	b.answers("pw")
	finishOK(t, p, b)
}

func TestCLIChunkedPrompt(t *testing.T) {
	t.Parallel()
	p := runCLI(t, "chunked")
	b := openBrowser(t, p)
	if asked := b.answers("pw"); asked[0].Prompt != "Password:" {
		t.Errorf("prompt %q", asked[0].Prompt)
	}
	finishOK(t, p, b)
}

func TestCLICommandGivesUpWhileWaiting(t *testing.T) {
	t.Parallel()
	p := runCLI(t, "self-timeout")
	b := openBrowser(t, p)
	s := b.waitDone()
	code, out, _ := p.wait(15 * time.Second)
	if code != 2 || *s.Done != (doneState{2, "exit"}) || s.Waiting != nil || !strings.Contains(out, "timed out") {
		t.Errorf("code %d, state %s, out %q", code, s.raw, out)
	}
}

// A late answer to a prompt the command gave up on is not written: it would be shown and read as
// the answer to the next question.
func TestCLILateAnswerIsDropped(t *testing.T) {
	t.Parallel()
	p := runCLI(t, "give-up-then-confirm")
	b := openBrowser(t, p)
	w := b.waitFor(func(s state) bool { return s.Waiting != nil }).Waiting
	s := b.waitFor(func(s state) bool { return s.Waiting == nil }) // withdrawn once echo is back on
	if len(s.History) != 1 || !s.History[0].Dropped {
		t.Errorf("state %s", s.raw)
	}
	if st := b.send(w.ID, password); st == 200 {
		t.Error("a withdrawn prompt accepted an answer")
	}
	code, out, errOut := p.wait(15 * time.Second)
	if code != 0 || strings.Contains(out, password) || !strings.Contains(out, "got (nothing)") ||
		!strings.Contains(errOut, "withdrawn") {
		t.Errorf("code %d, out %q, err %q", code, out, errOut)
	}
}

// --- Need settings ---

func TestCLILoginNeedsPromptConfig(t *testing.T) {
	t.Parallel()
	p := runCLI(t, "login")
	if p.url(3*time.Second) != "" { // the user name (echo on) is not asked by default
		t.Error("asked by default")
	}
	p.stop()
	p = runCLI(t, "login", "--prompt", loginPrompt, "--allow-echo")
	b := openBrowser(t, p)
	asked := b.answers("alice", "pw", "123456")
	got := [][2]any{}
	for _, w := range asked {
		got = append(got, [2]any{w.Prompt, w.Secret})
	}
	want := [][2]any{{"Username:", false}, {"Password:", true}, {"OTP code:", false}}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("asked %v, want %v", got, want)
			break
		}
	}
	_, out := finishOK(t, p, b)
	if !strings.Contains(out, "Username:") || strings.Contains(out, "alice") || strings.Contains(out, "123456") {
		t.Errorf("values sent with echo on must be removed from the output: %q", out)
	}
}

func TestCLINoOutput(t *testing.T) {
	t.Parallel()
	p := runCLI(t, "login", "--prompt", loginPrompt, "--allow-echo", "--no-output")
	b := openBrowser(t, p)
	b.answers("alice", "pw", "123456")
	s := b.waitDone()
	code, out, _ := p.wait(15 * time.Second)
	if code != 0 || *s.Done != (doneState{0, "exit"}) || out != "" {
		t.Errorf("code %d, done %+v, out %q", code, s.Done, out)
	}
}

func TestCLIConfirmNeedsPromptConfig(t *testing.T) {
	t.Parallel()
	p := runCLI(t, "confirm")
	if p.url(3*time.Second) != "" {
		t.Error("asked by default")
	}
	p.stop()
	p = runCLI(t, "confirm", "--prompt", `(?i)(\[y/n\]|password)[^\n]*:\s*$`, "--allow-echo")
	b := openBrowser(t, p)
	if asked := b.answers("y", "pw"); asked[0].Secret || !asked[1].Secret {
		t.Errorf("secret %v %v", asked[0].Secret, asked[1].Secret)
	}
	finishOK(t, p, b)
}

func TestCLIJapaneseNeedsPromptConfig(t *testing.T) {
	t.Parallel()
	p := runCLI(t, "japanese")
	if p.url(3*time.Second) != "" {
		t.Error("asked by default")
	}
	p.stop()
	p = runCLI(t, "japanese", "--prompt", `パスワード[:：]\s*$`)
	b := openBrowser(t, p)
	if asked := b.answers("pw"); asked[0].Prompt != "パスワード:" {
		t.Errorf("prompt %q", asked[0].Prompt)
	}
	finishOK(t, p, b)
}

func TestCLINoColonNeedsPromptConfig(t *testing.T) {
	t.Parallel()
	p := runCLI(t, "no-colon")
	if p.url(3*time.Second) != "" {
		t.Error("asked by default")
	}
	p.stop()
	p = runCLI(t, "no-colon", "--prompt", `PIN>\s*$`)
	b := openBrowser(t, p)
	b.answers("1234")
	finishOK(t, p, b)
}

func TestCLICursesNeedsTerm(t *testing.T) {
	t.Parallel()
	p := runCLI(t, "curses-ui") // like cron: no TERM, so curses cannot start
	if p.url(3*time.Second) != "" {
		t.Error("asked without TERM")
	}
	code, out, _ := p.wait(15 * time.Second)
	if code == 0 || !strings.Contains(out, "setupterm") {
		t.Errorf("code %d, out %q", code, out)
	}
	p = start(t, nil, "env", "TERM=xterm", "python3", testcli, "curses-ui")
	b := openBrowser(t, p)
	if asked := b.answers("pw"); asked[0].Prompt != "Password:" {
		t.Errorf("prompt %q", asked[0].Prompt)
	}
	finishOK(t, p, b)
}

// --- Work as is ---

func TestCLIOutputWhileWaiting(t *testing.T) {
	t.Parallel()
	p := runCLI(t, "noisy")
	b := openBrowser(t, p)
	w := b.waitFor(func(s state) bool { return s.Waiting != nil }).Waiting
	time.Sleep(2500 * time.Millisecond) // output while waiting does not end the wait
	if st := b.send(w.ID, "pw"); st != 200 {
		t.Errorf("send: %d", st)
	}
	if _, out := finishOK(t, p, b); !strings.Contains(out, "heartbeat") {
		t.Errorf("out %q", out)
	}
}

func TestCLICStdioFlushesPromptBeforeRead(t *testing.T) {
	t.Parallel()
	bin := filepath.Join(t.TempDir(), "testcli_c")
	if out, err := exec.Command("gcc", "-o", bin, "../testcli/testcli_c.c").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	p := start(t, nil, bin)
	b := openBrowser(t, p)
	if asked := b.answers("pw"); asked[0].Prompt != "Password:" {
		t.Errorf("prompt %q", asked[0].Prompt)
	}
	finishOK(t, p, b)
}

func TestCLILongPollReconnects(t *testing.T) {
	t.Parallel()
	p := runCLI(t, "long-wait")
	b := openBrowser(t, p)
	b.answers("pw")
	v := b.waitFor(func(s state) bool { return s.Waiting == nil }).V
	begin := time.Now()
	if s := b.state(v); s.V != v { // returns after 25 seconds without a change; the page polls again
		t.Errorf("v %d, want %d", s.V, v)
	}
	if d := time.Since(begin); d < 20*time.Second {
		t.Errorf("returned after %v", d)
	}
	if asked := b.answers("key2"); asked[0].Prompt != "Passphrase for second key:" {
		t.Errorf("prompt %q", asked[0].Prompt)
	}
	finishOK(t, p, b)
}

// --- Cannot be handled ---

func TestCLISpinnerCannotBeDetected(t *testing.T) {
	t.Parallel()
	p := runCLI(t, "spinner")
	if p.url(4*time.Second) != "" { // the output never stops, so there is no moment to check
		t.Error("detected")
	}
	p.stop()
}

func TestCLINoFlushCannotBeDetected(t *testing.T) {
	t.Parallel()
	p := runCLI(t, "no-flush")
	if p.url(4*time.Second) != "" { // the prompt never reaches the terminal
		t.Error("detected")
	}
	p.stop()
}
