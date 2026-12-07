package e2e

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// --- Real commands ---

func TestSudoSuccess(t *testing.T) {
	t.Parallel()
	p := start(t, nil, "sudo", "-k", "id")
	b := openBrowser(t, p)
	w, st := b.answer(password)
	if st != 200 || w.Prompt != "[sudo] password for dev:" || !w.Secret {
		t.Fatalf("got %+v %d", w, st)
	}
	s := b.waitDone()
	if *s.Done != (doneState{0, "exit"}) {
		t.Errorf("done %+v", s.Done)
	}
	code, out, _ := p.wait(10 * time.Second)
	if code != 0 || !strings.Contains(out, "uid=0(root)") {
		t.Errorf("code %d, out %q", code, out)
	}
	if strings.Contains(out, password) { // echo is off, so it is not in the output
		t.Error("password in the output")
	}
	if strings.Contains(s.raw, "uid=0") || strings.Contains(s.raw, "-k") { // no output or arguments on the page
		t.Errorf("state shows output or arguments: %s", s.raw)
	}
}

func TestTwoPromptsInOnePage(t *testing.T) {
	t.Parallel()
	p := start(t, []string{"--label", "二段階のテスト"}, "python3", "-c", twoPrompts)
	url := p.mustURL()
	b := newBrowser(t, url)
	b.open()
	asked := b.answers("p1", "1234")
	if asked[0].Prompt != "Password:" || asked[1].Prompt != "PIN:" {
		t.Errorf("prompts %q %q", asked[0].Prompt, asked[1].Prompt)
	}
	s := b.waitDone()
	if s.Label != "二段階のテスト" || len(s.History) != 2 || s.History[0].Prompt != "Password:" || s.History[1].Prompt != "PIN:" {
		t.Errorf("state %s", s.raw)
	}
	if *s.Done != (doneState{0, "exit"}) {
		t.Errorf("done %+v", s.Done)
	}
	_, out, errOut := p.wait(10 * time.Second)
	if !strings.Contains(out, "ok") {
		t.Errorf("out %q", out)
	}
	if n := strings.Count(errOut, url); n != 2 { // the same URL for both prompts
		t.Errorf("URL logged %d times", n)
	}
}

func TestMaxInputsStopsAtTheNextPrompt(t *testing.T) {
	t.Parallel()
	p := start(t, []string{"--max-inputs", "1"}, "python3", "-c", twoPrompts)
	b := openBrowser(t, p)
	if _, st := b.answer("p1"); st != 200 {
		t.Fatalf("send: %d", st)
	}
	if s := b.waitDone(); *s.Done != (doneState{124, "max_inputs"}) || len(s.History) != 1 {
		t.Errorf("state %s", s.raw)
	}
	if code, _, _ := p.wait(15 * time.Second); code != 124 {
		t.Errorf("code %d", code)
	}
}

func TestUnpublishAfterAnswerAndRepublish(t *testing.T) {
	t.Parallel()
	script := "import getpass, time; a = getpass.getpass('Password: '); time.sleep(3); b = getpass.getpass('PIN: ');" +
		" print('ok' if (a, b) == ('p1', '1234') else 'ng')"
	p := start(t, []string{"--unpublish-after", "1s"}, "python3", "-c", script)
	first := p.mustURL()
	b := newBrowser(t, first)
	b.open()
	b.answers("p1")
	if s := b.waitFor(func(s state) bool { return s.Closed || s.Done != nil }); !s.Closed {
		t.Fatalf("not closed: %s", s.raw)
	}
	second := p.mustURL()
	if second == first {
		t.Fatal("the same URL after reopening")
	}
	if st, _, _ := newBrowser(t, first).request("GET", "", nil, ""); st == 200 {
		t.Error("the first URL still works")
	}
	b2 := newBrowser(t, second)
	b2.open()
	b2.answers("1234")
	if s := b2.waitDone(); *s.Done != (doneState{0, "exit"}) {
		t.Errorf("done %+v", s.Done)
	}
	code, out, errOut := p.wait(15 * time.Second)
	if code != 0 || !strings.Contains(out, "ok") || !strings.Contains(errOut, "closed the page") {
		t.Errorf("code %d, out %q, err %q", code, out, errOut)
	}
}

func TestSecondBrowserAndBadRequestsRejected(t *testing.T) {
	t.Parallel()
	p := start(t, nil, "python3", "-c", twoPrompts)
	url := p.mustURL()
	b := newBrowser(t, url)
	b.open()
	other := newBrowser(t, url)
	if st := other.open(); st != 403 {
		t.Errorf("second browser: %d", st)
	}
	if st, _, _ := other.request("GET", "/state", nil, ""); st != 403 {
		t.Errorf("second browser state: %d", st)
	}
	if st := newBrowser(t, url+"x").open(); st != 404 {
		t.Errorf("wrong token: %d", st)
	}
	w := b.waitFor(func(s state) bool { return s.Waiting != nil }).Waiting
	for _, c := range []struct {
		name string
		got  int
		want int
	}{
		{"other browser", other.send(w.ID, "p1"), 403},
		{"wrong id", b.send("wrong-id", "p1"), 409},
		{"control character", b.send(w.ID, "p1\nrm -rf /"), 400},
	} {
		if c.got != c.want {
			t.Errorf("%s: %d, want %d", c.name, c.got, c.want)
		}
	}
	if st, _, _ := b.request("POST", "/input", []byte("id=x&value=y"), "application/x-www-form-urlencoded"); st != 415 {
		t.Errorf("form: %d", st)
	}
	if st := b.send(w.ID, "p1"); st != 200 {
		t.Errorf("send: %d", st)
	}
	if st := b.send(w.ID, "p1"); st != 409 {
		t.Errorf("send twice: %d", st)
	}
	b.answer("1234")
	p.wait(10 * time.Second)
	if st, _, _ := newBrowser(t, url).request("GET", "", nil, ""); st != 0 { // closed after the end
		t.Errorf("still serving: %d", st)
	}
}

func TestWrongPasswordHitsMaxRepeats(t *testing.T) {
	t.Parallel()
	p := start(t, []string{"--max-repeats", "2"}, "sudo", "-k", "id")
	b := openBrowser(t, p)
	w1, _ := b.answer("wrong")
	w2, _ := b.answer("wrong")
	if w1.Count != 1 || w2.Count != 2 {
		t.Errorf("counts %d %d", w1.Count, w2.Count)
	}
	s := b.waitDone()
	if *s.Done != (doneState{124, "max_repeats"}) {
		t.Errorf("done %+v", s.Done)
	}
	if len(s.History) != 1 || s.History[0].Prompt != "[sudo] password for dev:" || s.History[0].Count != 2 {
		t.Errorf("history %s", s.raw)
	}
	code, out, errOut := p.wait(20 * time.Second)
	if code != 124 || !strings.Contains(errOut, "more than 2 times") || strings.Contains(out, "uid=0") {
		t.Errorf("code %d\nout %q\nerr %q", code, out, errOut)
	}
}

func TestTimeoutStopsCommand(t *testing.T) {
	t.Parallel()
	p := start(t, []string{"--input-timeout", "1s"}, "sudo", "-k", "id")
	b := openBrowser(t, p)
	s := b.waitDone()
	if *s.Done != (doneState{124, "timeout"}) {
		t.Errorf("done %+v", s.Done)
	}
	code, _, errOut := p.wait(20 * time.Second)
	if code != 124 || !strings.Contains(errOut, "no input before the deadline") {
		t.Errorf("code %d, err %q", code, errOut)
	}
}

func TestUnopenedPageDoesNotBlockExit(t *testing.T) {
	t.Parallel()
	begin := time.Now()
	p := start(t, []string{"--input-timeout", "1s"}, "sudo", "-k", "id")
	p.wait(20 * time.Second)
	if d := time.Since(begin); d > 5*time.Second { // no bound browser: do not wait for the grace period
		t.Errorf("took %v", d)
	}
}

func TestSSHKeygenPassphrase(t *testing.T) {
	t.Parallel()
	key := filepath.Join(t.TempDir(), "k")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "keypass", "-f", key).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	p := start(t, nil, "ssh-keygen", "-y", "-f", key)
	b := openBrowser(t, p)
	w, _ := b.answer("keypass")
	if !strings.Contains(w.Prompt, "Enter passphrase") {
		t.Errorf("prompt %q", w.Prompt)
	}
	code, out, _ := p.wait(10 * time.Second)
	if code != 0 || !strings.Contains(out, "ssh-ed25519 ") {
		t.Errorf("code %d, out %q", code, out)
	}
}

func TestStopReachesTheWholeProcessGroup(t *testing.T) {
	t.Parallel()
	pidFile := filepath.Join(t.TempDir(), "pid")
	// sh stays as the parent (a command follows), as in a wrapper script. The program shows an echo-off prompt
	// but does not read the terminal and ignores SIGHUP, so it outlives sh unless the stop signal reaches it too.
	script := `python3 -c "import os, signal, sys, termios, time; signal.signal(signal.SIGHUP, signal.SIG_IGN); open('` + pidFile +
		`', 'w').write(str(os.getpid())); a = termios.tcgetattr(0); a[3] &= ~termios.ECHO; termios.tcsetattr(0, termios.TCSANOW, a);` +
		` sys.stdout.write('Password: '); sys.stdout.flush(); time.sleep(60)"; echo after`
	p := start(t, []string{"--input-timeout", "1s"}, "sh", "-c", script)
	p.mustURL()
	begin := time.Now()
	if code, _, _ := p.wait(15 * time.Second); code != 124 || time.Since(begin) > 6*time.Second { // well before the 10 s SIGKILL
		t.Errorf("code %d after %v", code, time.Since(begin))
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(string(b))
	time.Sleep(200 * time.Millisecond)
	// In a container without an init, a killed orphan stays a zombie (state Z), which counts as stopped.
	if st, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil && !strings.Contains(string(st), ") Z ") {
		syscall.Kill(pid, syscall.SIGKILL)
		t.Error("the program started by the script is still running")
	}
}

func TestEchoOnPromptIsIgnoredByDefault(t *testing.T) {
	t.Parallel()
	p := start(t, []string{"--input-timeout", "1s"}, "sh", "-c", "printf 'Password: '; read x; echo got")
	if u := p.url(2 * time.Second); u != "" {
		t.Errorf("asked for an echo-on prompt: %s", u)
	}
	p.stop()
}

// --- More cases ---

func TestGetDoesNotBind(t *testing.T) {
	t.Parallel()
	p := start(t, []string{"--input-timeout", "5s"}, "sudo", "-k", "id")
	url := p.mustURL()
	if st, _, _ := newBrowser(t, url).request("GET", "", nil, ""); st != 200 { // e.g. a link preview
		t.Fatalf("GET: %d", st)
	}
	b := newBrowser(t, url)
	if st := b.open(); st != 204 {
		t.Errorf("open after a GET by another client: %d", st)
	}
	if st := b.open(); st != 204 { // reload by the bound browser
		t.Errorf("reopen: %d", st)
	}
	p.stop()
}

func TestNoListenBeforePrompt(t *testing.T) {
	t.Parallel()
	port := freePort(t)
	p := startEnv(t, baseEnv(t), "run", "--port", fmt.Sprint(port), "--", "sh", "-c", "sleep 2")
	time.Sleep(time.Second)
	if c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
		c.Close()
		t.Error("listening before any prompt")
	}
	if code, _, _ := p.wait(10 * time.Second); code != 0 {
		t.Errorf("code %d", code)
	}
}

func TestExitCodes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		args []string
		code int
		err  string
	}{
		{"bad option", []string{"run", "--max-repeats", "0", "--", "true"}, 125, "max_repeats"},
		{"no command", []string{"run"}, 125, "no command"},
		{"not executable", []string{"run", "--", "/etc/passwd"}, 126, "permission denied"},
		{"not found", []string{"run", "--", "/nonexistent/cmd"}, 127, "no such file"},
		{"not in PATH", []string{"run", "--", "no-such-command-askpw"}, 127, "not found"},
		{"command's code", []string{"run", "--", "sh", "-c", "exit 7"}, 7, ""},
		{"command killed", []string{"run", "--", "sh", "-c", "kill -9 $$"}, 137, ""},
		{"help", []string{"run", "-h"}, 0, "usage"},
		{"cloudflare status, config missing", []string{"cloudflare", "status", "--config", "/nonexistent/config.toml", "--hostname", "a.example.com"}, 2, "not found"},
	} {
		code, out, errOut := startEnv(t, baseEnv(t), c.args...).wait(10 * time.Second)
		if code != c.code || !strings.Contains(out+errOut, c.err) { // help goes to stdout
			t.Errorf("%s: code %d, err %q", c.name, code, errOut)
		}
	}
}

func TestKillAfterTenSeconds(t *testing.T) {
	t.Parallel()
	begin := time.Now()
	p := start(t, []string{"--input-timeout", "1s"}, "sh", "-c", `trap "" TERM; printf 'Password: '; stty -echo; read x`)
	code, _, errOut := p.wait(30 * time.Second)
	d := time.Since(begin)
	if code != 124 || !strings.Contains(errOut, "sending SIGKILL") || d < 10*time.Second {
		t.Errorf("code %d after %v, err %q", code, d, errOut)
	}
}

func TestLeftoverChildKeepingPTY(t *testing.T) {
	t.Parallel()
	begin := time.Now()
	p := start(t, nil, "sh", "-c", "sleep 30 & echo started")
	code, out, _ := p.wait(10 * time.Second)
	if code != 0 || !strings.Contains(out, "started") || time.Since(begin) > 5*time.Second {
		t.Errorf("code %d after %v, out %q", code, time.Since(begin), out)
	}
}

func TestConfigFile(t *testing.T) {
	t.Parallel()
	env := baseEnv(t)
	dir := strings.TrimPrefix(env[0], "XDG_CONFIG_HOME=")
	os.MkdirAll(filepath.Join(dir, "askpw"), 0o700)
	file := filepath.Join(dir, "askpw", "config.toml")
	os.WriteFile(file, []byte("label = \"from-file\"\nport = 0\ninput_timeout = \"1s\"\n"), 0o600)
	p := startEnv(t, env, "run", "--", "sudo", "-k", "id")
	b := openBrowser(t, p)
	if s := b.waitDone(); s.Label != "from-file" || s.Done.Reason != "timeout" {
		t.Errorf("state %s", s.raw)
	}
	p.wait(10 * time.Second)

	os.WriteFile(file, []byte("label = \"x\"\ninput_timeout = 5\n"), 0o600)
	code, _, errOut := startEnv(t, env, "run", "--", "true").wait(10 * time.Second)
	if code != 125 || !strings.Contains(errOut, "config.toml:2") {
		t.Errorf("bad file: code %d, err %q", code, errOut)
	}
}

func TestLangJa(t *testing.T) {
	t.Parallel()
	p := start(t, []string{"--lang", "ja", "--input-timeout", "1s"}, "sudo", "-k", "id")
	b := openBrowser(t, p)
	if _, page, _ := b.request("GET", "", nil, ""); !strings.Contains(page, `lang="ja"`) || !strings.Contains(page, "入力を待っています") {
		t.Errorf("page is not Japanese")
	}
	_, _, errOut := p.wait(20 * time.Second)
	if !strings.Contains(errOut, "入力を待っています") || !strings.Contains(errOut, "期限までに入力がなかった") {
		t.Errorf("err %q", errOut)
	}
}
