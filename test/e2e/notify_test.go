package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestNotifyEventsOrderAndFields(t *testing.T) {
	t.Parallel()
	r := newRecorder(t)
	p := start(t, []string{"--label", "二段階", "--notify-cmd", r.path}, "python3", "-c", twoPrompts)
	url := r.wait(1)[0]["url"].(string)
	b := newBrowser(t, url)
	b.open()
	b.answer("p1")
	r.wait(2)
	b.answer("1234")
	b.waitDone()
	code, _, errOut := p.wait(30 * time.Second)
	if code != 0 {
		t.Errorf("code %d", code)
	}
	ev := r.events()
	if len(ev) != 3 || ev[0]["event"] != "prompt" || ev[0]["prompt"] != "Password:" ||
		ev[1]["event"] != "prompt" || ev[1]["prompt"] != "PIN:" || ev[2]["event"] != "done" {
		t.Fatalf("events %v", ev)
	}
	for _, e := range ev {
		if e["session"] != ev[0]["session"] || e["version"] != 1.0 || e["label"] != "二段階" {
			t.Errorf("common fields %v", e)
		}
	}
	if ev[1]["url"] != url || ev[0]["secret"] != true || ev[0]["count"] != 1.0 {
		t.Errorf("prompt fields %v", ev[0])
	}
	if _, err := time.Parse(time.RFC3339, ev[0]["expires_at"].(string)); err != nil {
		t.Errorf("expires_at: %v", err)
	}
	if ev[2]["code"] != 0.0 || ev[2]["reason"] != "exit" {
		t.Errorf("done %v", ev[2])
	}
	if strings.Contains(errOut, url[strings.LastIndex(url, "/")+1:]) { // with a notifier, the URL is not logged
		t.Errorf("token in the log: %q", errOut)
	}
}

func TestNotifyDoneReasonTimeout(t *testing.T) {
	t.Parallel()
	r := newRecorder(t)
	p := start(t, []string{"--input-timeout", "1s", "--notify-cmd", r.path}, "sudo", "-k", "id")
	code, _, _ := p.wait(30 * time.Second)
	ev := r.events()
	if code != 124 || len(ev) != 2 || ev[0]["event"] != "prompt" || ev[1]["event"] != "done" ||
		ev[1]["reason"] != "timeout" || ev[1]["code"] != 124.0 {
		t.Errorf("code %d, events %v", code, ev)
	}
}

func TestNotifyDoneReasonMaxRepeats(t *testing.T) {
	t.Parallel()
	r := newRecorder(t)
	p := start(t, []string{"--max-repeats", "1", "--notify-cmd", r.path}, "sudo", "-k", "id")
	b := newBrowser(t, r.wait(1)[0]["url"].(string))
	b.open()
	b.answer("wrong")
	p.wait(30 * time.Second)
	if ev := r.events(); ev[len(ev)-1]["reason"] != "max_repeats" {
		t.Errorf("events %v", ev)
	}
}

func TestNotifyFailingNotifierDoesNotStopCommand(t *testing.T) {
	t.Parallel()
	r := newRecorder(t)
	r.path = writeScript(t, "notify", "#!/bin/sh\ncat >> '"+r.file+"'; echo >> '"+r.file+"'; exit 3\n")
	p := start(t, []string{"--notify-cmd", r.path}, "sudo", "-k", "id")
	b := newBrowser(t, r.wait(1)[0]["url"].(string))
	b.open()
	b.answer(password)
	code, out, errOut := p.wait(30 * time.Second)
	if code != 0 || !strings.Contains(out, "uid=0") || !strings.Contains(errOut, "notification command failed (prompt): exit status 3") {
		t.Errorf("code %d\nout %q\nerr %q", code, out, errOut)
	}
}

func TestNotifySlowNotifierIsKilled(t *testing.T) {
	t.Parallel()
	slow := writeScript(t, "notify", "#!/bin/sh\nexec sleep 30\n")
	begin := time.Now()
	p := start(t, []string{"--input-timeout", "1s", "--notify-cmd", slow, "--notify-timeout", "1s"}, "sudo", "-k", "id")
	_, _, errOut := p.wait(30 * time.Second)
	if d := time.Since(begin); d > 10*time.Second {
		t.Errorf("took %v", d)
	}
	for _, ev := range []string{"prompt", "done"} {
		if !strings.Contains(errOut, "did not finish within 1s; stopped it ("+ev+")") {
			t.Errorf("no timeout log for %s: %q", ev, errOut)
		}
	}
}

func TestNotifyMissingNotifier(t *testing.T) {
	t.Parallel()
	p := start(t, []string{"--notify-cmd", "/nonexistent/notify"}, "sudo", "-k", "id")
	code, _, errOut := p.wait(10 * time.Second) // checked before the command starts
	if code != 125 || !strings.Contains(errOut, "/nonexistent/notify") {
		t.Errorf("code %d, err %q", code, errOut)
	}
}

// SampleNotifierTest: examples/notifiers/ntfy.sh against a fake ntfy server.
func TestNotifyNtfySample(t *testing.T) {
	t.Parallel()
	type req struct {
		path, auth string
		body       map[string]any
	}
	var (
		mu  sync.Mutex
		got []req
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var m map[string]any
		json.Unmarshal(data, &m)
		mu.Lock()
		got = append(got, req{r.URL.Path, r.Header.Get("Authorization"), m})
		mu.Unlock()
	}))
	defer srv.Close()
	prompt := `{"version":1,"event":"prompt","time":"2026-12-06T22:00:00+09:00","session":"ab12cd34","label":"バックアップ","host":"nas","prompt":"[sudo] password for dev:","count":2,"secret":true,"url":"https://example.test/TOKEN123","expires_at":"2026-12-06T22:05:00+09:00"}`
	done := `{"version":1,"event":"done","time":"2026-12-06T22:01:00+09:00","session":"ab12cd34","label":"バックアップ","host":"nas","code":124,"reason":"timeout"}`
	sample, _ := filepath.Abs("../../examples/notifiers/ntfy.sh")
	run := func(event string, env ...string) {
		cmd := exec.Command(sample)
		cmd.Stdin = strings.NewReader(event)
		cmd.Env = append(os.Environ(), append(env, "NTFY_URL="+srv.URL, "NTFY_TOPIC=ask")...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	run(prompt, "NTFY_TOKEN=tk_secret")
	run(done)
	if len(got) != 2 {
		t.Fatalf("requests %v", got)
	}
	m1, m2 := got[0].body, got[1].body
	if got[0].path != "/" || got[0].auth != "Bearer tk_secret" || got[1].auth != "" {
		t.Errorf("requests %v", got)
	}
	url := "https://example.test/TOKEN123"
	if m1["topic"] != "ask" || m1["title"] != "Input requested: バックアップ" || m1["click"] != url ||
		m1["message"] != "nas: [sudo] password for dev: (attempt 2)\nExpires at 22:05 +09:00" ||
		m1["actions"].([]any)[0].(map[string]any)["url"] != url {
		t.Errorf("prompt message %v", m1)
	}
	if m2["title"] != "Finished: バックアップ" || m2["message"] != "nas: exit code 124 (timeout)" {
		t.Errorf("done message %v", m2)
	}
}

// examples/notifiers/cloudflare-email.sh against a fake Cloudflare Email Sending API.
func TestNotifyCloudflareEmailSample(t *testing.T) {
	t.Parallel()
	const account = "0123456789abcdef0123456789abcdef"
	var (
		mu       sync.Mutex
		bodies   []map[string]any
		path     string
		auth     string
		rejected bool // answer as for an unverified recipient
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var m map[string]any
		json.Unmarshal(data, &m)
		mu.Lock()
		defer mu.Unlock()
		bodies = append(bodies, m)
		path, auth = r.URL.Path, r.Header.Get("Authorization")
		if rejected {
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"success":false,"errors":[{"code":10208,"message":"email.sending.error.recipient_plan_restricted"}],"result":null}`))
			return
		}
		w.Write([]byte(`{"success":true,"errors":[],"result":{"message_id":"<1@example.com>","delivered":["me@example.com"]}}`))
	}))
	defer srv.Close()
	prompt := `{"version":1,"event":"prompt","label":"backup","host":"nas","prompt":"Password:","count":1,"secret":true,"url":"https://example.test/TOKEN123","expires_at":"2026-12-06T22:05:00Z"}`
	done := `{"version":1,"event":"done","label":"backup","host":"nas","code":0,"reason":"exit"}`
	sample, _ := filepath.Abs("../../examples/notifiers/cloudflare-email.sh")
	run := func(event string) ([]byte, error) {
		cmd := exec.Command(sample)
		cmd.Stdin = strings.NewReader(event)
		cmd.Env = append(os.Environ(), "CF_MAIL_API_URL="+srv.URL, "CF_MAIL_ACCOUNT_ID="+account,
			"CF_MAIL_TOKEN=cf_secret", "CF_MAIL_FROM=askpw@example.com", "CF_MAIL_TO=me@example.com")
		return cmd.CombinedOutput()
	}
	if out, err := run(prompt); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if out, err := run(done); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if path != "/accounts/"+account+"/email/sending/send" || auth != "Bearer cf_secret" || len(bodies) != 2 {
		t.Fatalf("path %q auth %q bodies %v", path, auth, bodies)
	}
	m1, m2 := bodies[0], bodies[1]
	if m1["from"] != "askpw@example.com" || m1["to"] != "me@example.com" || m1["subject"] != "Input requested: backup" ||
		m1["text"] != "nas: Password:\nExpires at 22:05 UTC\n\nOpen the page to answer:\nhttps://example.test/TOKEN123\n" {
		t.Errorf("prompt mail %v", m1)
	}
	if m2["subject"] != "Finished: backup" || m2["text"] != "nas: exit code 0\n" {
		t.Errorf("done mail %v", m2)
	}

	mu.Lock()
	rejected = true
	mu.Unlock()
	out, err := run(prompt)
	if err == nil || !strings.Contains(string(out), "10208") || strings.Contains(string(out), "cf_secret") {
		t.Errorf("rejected: err %v, output %q", err, out)
	}
}
