// Package e2e runs the askpw binary as a black box: it starts the process and drives the page over HTTP.
// Run it in the development container (make e2e): it needs sudo (user dev), python3, gcc and ssh-keygen.
package e2e

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	password   = "devpass" // the password of user dev (Dockerfile)
	twoPrompts = "import getpass; a = getpass.getpass('Password: '); b = getpass.getpass('PIN: ');" +
		" print('ok' if (a, b) == ('p1', '1234') else 'ng')"
)

var (
	askpw   string // the built binary
	testcli string // test/testcli/testcli.py
	urlRe   = regexp.MustCompile(`https?://\S+`)
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "askpw-e2e")
	if err != nil {
		panic(err)
	}
	askpw = filepath.Join(dir, "askpw")
	if out, err := exec.Command("go", "build", "-buildvcs=false", "-tags", "askpw_test", "-o", askpw, "../../cmd/askpw").CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "build failed: %v\n%s", err, out)
		os.Exit(1)
	}
	testcli, _ = filepath.Abs("../testcli/testcli.py")
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// proc is a running askpw. Its output is collected in the background.
type proc struct {
	t        *testing.T
	cmd      *exec.Cmd
	mu       sync.Mutex
	out, err bytes.Buffer
	lines    chan string // stderr lines
	done     chan struct{}
}

// baseEnv isolates askpw from the user's config file. TERM is removed, as under cron.
func baseEnv(t *testing.T) []string {
	env := []string{"XDG_CONFIG_HOME=" + t.TempDir()}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "ASKPW_") && !strings.HasPrefix(kv, "XDG_CONFIG_HOME=") &&
			!strings.HasPrefix(kv, "TUNNEL_TOKEN=") && !strings.HasPrefix(kv, "TERM=") {
			env = append(env, kv)
		}
	}
	return env
}

// start runs "askpw run --port 0 opts -- cmd...".
func start(t *testing.T, opts []string, cmd ...string) *proc {
	t.Helper()
	return startEnv(t, baseEnv(t), append(append([]string{"run", "--port", "0"}, opts...), append([]string{"--"}, cmd...)...)...)
}

func startEnv(t *testing.T, env []string, args ...string) *proc {
	t.Helper()
	p := &proc{t: t, lines: make(chan string, 1000), done: make(chan struct{})}
	p.cmd = exec.Command(askpw, args...)
	p.cmd.Env = env
	stdout, _ := p.cmd.StdoutPipe()
	stderr, _ := p.cmd.StderrPipe()
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		b := make([]byte, 4096)
		for {
			n, err := stdout.Read(b)
			p.mu.Lock()
			p.out.Write(b[:n])
			p.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			p.mu.Lock()
			p.err.WriteString(sc.Text() + "\n")
			p.mu.Unlock()
			select {
			case p.lines <- sc.Text():
			default: // nobody reads; do not block askpw
			}
		}
	}()
	go func() { wg.Wait(); p.cmd.Wait(); close(p.done) }()
	t.Cleanup(func() {
		select {
		case <-p.done:
		default:
			p.cmd.Process.Kill()
			<-p.done
		}
	})
	return p
}

// url is the first URL logged within timeout, or "" (the prompt was not detected).
func (p *proc) url(timeout time.Duration) string {
	end := time.After(timeout)
	for {
		select {
		case l := <-p.lines:
			if u := urlRe.FindString(l); u != "" {
				return u
			}
		case <-end:
			return ""
		case <-p.done:
			return ""
		}
	}
}

func (p *proc) mustURL() string {
	p.t.Helper()
	u := p.url(10 * time.Second)
	if u == "" {
		p.t.Fatalf("no URL logged; stderr:\n%s", p.stderr())
	}
	return u
}

func (p *proc) stdout() string { p.mu.Lock(); defer p.mu.Unlock(); return p.out.String() }
func (p *proc) stderr() string { p.mu.Lock(); defer p.mu.Unlock(); return p.err.String() }

// wait waits for askpw to exit and returns the exit code, stdout and stderr.
func (p *proc) wait(timeout time.Duration) (int, string, string) {
	p.t.Helper()
	select {
	case <-p.done:
	case <-time.After(timeout):
		p.cmd.Process.Kill()
		<-p.done
		p.t.Fatalf("askpw did not exit within %v; stderr:\n%s", timeout, p.stderr())
	}
	return p.cmd.ProcessState.ExitCode(), p.stdout(), p.stderr()
}

// stop sends SIGTERM and waits.
func (p *proc) stop() (int, string, string) {
	p.cmd.Process.Signal(syscall.SIGTERM)
	return p.wait(20 * time.Second)
}

// browser is a minimal client that keeps one cookie, like the page.
type browser struct {
	t      *testing.T
	url    string
	sid    string
	header map[string]string // added to every request (the Access JWT)
	client *http.Client
}

func newBrowser(t *testing.T, url string) *browser {
	return &browser{t: t, url: url, header: map[string]string{}, client: &http.Client{Timeout: 40 * time.Second}}
}

func (b *browser) request(method, path string, body []byte, ctype string) (int, string, http.Header) {
	b.t.Helper()
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, b.url+path, r)
	if err != nil {
		b.t.Fatal(err)
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	if b.sid != "" {
		req.Header.Set("Cookie", "sid="+b.sid)
	}
	for k, v := range b.header {
		req.Header.Set(k, v)
	}
	res, err := b.client.Do(req)
	if err != nil {
		return 0, err.Error(), nil
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	for _, c := range res.Cookies() {
		if c.Name == "sid" {
			b.sid = c.Value
		}
	}
	return res.StatusCode, string(data), res.Header
}

// open loads the page and binds this browser (GET, then POST /session). It returns the first non-2xx status, or 204.
func (b *browser) open() int {
	b.t.Helper()
	if st, _, _ := b.request("GET", "", nil, ""); st != 200 {
		return st
	}
	st, _, _ := b.request("POST", "/session", nil, "")
	return st
}

type waitingState struct {
	ID        string `json:"id"`
	Prompt    string `json:"prompt"`
	Secret    bool   `json:"secret"`
	Count     int    `json:"count"`
	ExpiresIn int    `json:"expires_in"`
}

type doneState struct {
	Code   int    `json:"code"`
	Reason string `json:"reason"`
}

type state struct {
	V       int    `json:"v"`
	Label   string `json:"label"`
	Host    string `json:"host"`
	History []struct {
		Prompt  string `json:"prompt"`
		Count   int    `json:"count"`
		Dropped bool   `json:"dropped"`
	} `json:"history"`
	Waiting *waitingState `json:"waiting"`
	Done    *doneState    `json:"done"`
	Closed  bool          `json:"closed"`
	raw     string
}

func (b *browser) state(v int) state {
	b.t.Helper()
	st, body, _ := b.request("GET", fmt.Sprintf("/state?v=%d", v), nil, "")
	if st != 200 {
		b.t.Fatalf("state: %d %s", st, body)
	}
	var s state
	if err := json.Unmarshal([]byte(body), &s); err != nil {
		b.t.Fatal(err)
	}
	s.raw = body
	return s
}

func (b *browser) waitFor(cond func(state) bool) state {
	b.t.Helper()
	s := b.state(0)
	for !cond(s) {
		s = b.state(s.V)
	}
	return s
}

func (b *browser) send(id, value string) int {
	b.t.Helper()
	body, _ := json.Marshal(map[string]string{"id": id, "value": value})
	st, _, _ := b.request("POST", "/input", body, "application/json")
	return st
}

// answer waits for the next request and sends value.
func (b *browser) answer(value string) (*waitingState, int) {
	b.t.Helper()
	w := b.waitFor(func(s state) bool { return s.Waiting != nil || s.Done != nil }).Waiting
	if w == nil {
		b.t.Fatal("ended without waiting for input")
	}
	return w, b.send(w.ID, value)
}

// answers sends values in order; each must be accepted.
func (b *browser) answers(values ...string) []*waitingState {
	b.t.Helper()
	var asked []*waitingState
	for _, v := range values {
		w, st := b.answer(v)
		if st != 200 {
			b.t.Fatalf("send %q: %d", v, st)
		}
		asked = append(asked, w)
	}
	return asked
}

func (b *browser) waitDone() state {
	b.t.Helper()
	return b.waitFor(func(s state) bool { return s.Done != nil })
}

func openBrowser(t *testing.T, p *proc) *browser {
	t.Helper()
	b := newBrowser(t, p.mustURL())
	if st := b.open(); st != 204 {
		t.Fatalf("open: %d", st)
	}
	return b
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// writeScript writes an executable file in a new temporary directory.
func writeScript(t *testing.T, name, src string) string {
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(src), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// recorder is a --notify-cmd that appends each event to a file.
type recorder struct {
	t          *testing.T
	file, path string
}

func newRecorder(t *testing.T) *recorder {
	f := filepath.Join(t.TempDir(), "events.jsonl")
	return &recorder{t: t, file: f, path: writeScript(t, "notify", fmt.Sprintf("#!/bin/sh\ncat >> '%s'; echo >> '%s'\n", f, f))}
}

func readEvents(t *testing.T, file string) []map[string]any {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	var ev []map[string]any
	for _, l := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}
		var e map[string]any
		if err := json.Unmarshal([]byte(l), &e); err != nil {
			t.Fatalf("bad event %q: %v", l, err)
		}
		ev = append(ev, e)
	}
	return ev
}

func (r *recorder) events() []map[string]any { return readEvents(r.t, r.file) }

func (r *recorder) wait(n int) []map[string]any {
	r.t.Helper()
	end := time.Now().Add(15 * time.Second)
	for {
		ev := r.events()
		if len(ev) >= n {
			return ev
		}
		if time.Now().After(end) {
			r.t.Fatalf("fewer than %d events: %v", n, ev)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
