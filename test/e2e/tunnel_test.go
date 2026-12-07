package e2e

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// --publish cloudflared with the fake cloudflared, with the Access JWT check.

const (
	public     = "https://ask.example.test"
	teamDomain = "team.example.test"
	aud        = "aud-tag"
	email      = "me@example.test"
	tokenText  = "tk_test_secret"
)

// recordNotify also records whether the fake cloudflared was ready or stopped when the event came.
const recordNotify = `#!/usr/bin/env python3
import sys, os, json
e = json.load(sys.stdin); d = %q
e['ready_seen'] = os.path.exists(d + '/ready'); e['stopped_seen'] = os.path.exists(d + '/stopped')
open(d + '/events.jsonl', 'a').write(json.dumps(e) + '\n')
`

var accessKey *rsa.PrivateKey

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// jwt signs an Access JWT for mail with the test key.
func jwt(t *testing.T, mail string) string {
	if accessKey == nil {
		t.Fatal("no key")
	}
	now := time.Now().Unix()
	h, _ := json.Marshal(map[string]any{"alg": "RS256", "kid": "k1"})
	c, _ := json.Marshal(map[string]any{"aud": []string{aud}, "iss": "https://" + teamDomain,
		"exp": now + 300, "nbf": now - 10, "email": mail})
	in := b64(h) + "." + b64(c)
	sum := sha256.Sum256([]byte(in))
	sig, err := rsa.SignPKCS1v15(rand.Reader, accessKey, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return in + "." + b64(sig)
}

func init() {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	accessKey = k
}

// certsServer serves the test key as the team's Access certs.
func certsServer(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "alg": "RS256", "kid": "k1",
			"n": b64(accessKey.N.Bytes()), "e": b64(big.NewInt(int64(accessKey.E)).Bytes()),
		}}})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

type cfRun struct {
	*proc
	t    *testing.T
	dir  string // the fake cloudflared's log and the events
	port int
}

type cfOpts struct {
	mode     string // FAKE_CF_MODE
	noToken  bool
	certsURL string
	port     int
	opts     []string
}

func startCF(t *testing.T, o cfOpts, cmd ...string) *cfRun {
	t.Helper()
	if o.mode == "" {
		o.mode = "ok"
	}
	if o.certsURL == "" {
		o.certsURL = certsServer(t)
	}
	if o.port == 0 {
		o.port = freePort(t)
	}
	r := &cfRun{t: t, dir: t.TempDir(), port: o.port}
	py, _ := filepath.Abs("../fakecloudflared/fake_cloudflared.py")
	// cloudflared gets only PATH, HOME and TUNNEL_TOKEN, so the mode is written into a wrapper.
	fake := writeScript(t, "cloudflared",
		fmt.Sprintf("#!/bin/sh\nexport FAKE_CF_MODE=%s FAKE_CF_LOG='%s'\nexec python3 '%s' \"$@\"\n", o.mode, r.dir, py))
	notify := writeScript(t, "notify", fmt.Sprintf(recordNotify, r.dir))
	env := baseEnv(t)
	cfgDir := filepath.Join(strings.TrimPrefix(env[0], "XDG_CONFIG_HOME="), "askpw")
	os.MkdirAll(cfgDir, 0o700)
	if !o.noToken {
		os.WriteFile(filepath.Join(cfgDir, "tunnel-token"), []byte(tokenText), 0o600)
	}
	env = append(env, "ASKPW_ACCESS_CERTS_URL="+o.certsURL, "ASKPW_ACCESS_TEAM_DOMAIN="+teamDomain,
		"ASKPW_ACCESS_AUD="+aud, "ASKPW_ACCESS_EMAILS="+email)
	args := append([]string{"run", "--port", fmt.Sprint(o.port), "--publish", "cloudflared", "--cloudflared", fake,
		"--public-url", public, "--notify-cmd", notify}, o.opts...)
	r.proc = startEnv(t, env, append(append(args, "--"), cmd...)...)
	return r
}

func (r *cfRun) read(name string) []map[string]any {
	return readEvents(r.t, filepath.Join(r.dir, name))
}

func (r *cfRun) waitEvent(n int) []map[string]any {
	r.t.Helper()
	end := time.Now().Add(15 * time.Second)
	for {
		if ev := r.read("events.jsonl"); len(ev) >= n {
			return ev
		}
		if time.Now().After(end) {
			r.t.Fatalf("fewer than %d events; stderr:\n%s", n, r.stderr())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// browser opens the notified public URL through the local port, with a JWT for mail ("" for none).
func (r *cfRun) browser(url, mail string) *browser {
	r.t.Helper()
	if !strings.HasPrefix(url, public+"/") {
		r.t.Fatalf("URL %q", url)
	}
	b := newBrowser(r.t, fmt.Sprintf("http://127.0.0.1:%d", r.port)+strings.TrimPrefix(url, public))
	if mail != "" {
		b.header["Cf-Access-Jwt-Assertion"] = jwt(r.t, mail)
	}
	return b
}

func TestTunnelPublishOnceBeforeNotifyAndStopBeforeDone(t *testing.T) {
	t.Parallel()
	r := startCF(t, cfOpts{}, "python3", "-c", twoPrompts)
	b := r.browser(r.waitEvent(1)[0]["url"].(string), email)
	if st := b.open(); st != 204 {
		t.Fatalf("open: %d", st)
	}
	b.answer("p1")
	r.waitEvent(2)
	b.answer("1234")
	b.waitDone()
	code, _, errOut := r.wait(30 * time.Second)
	if code != 0 {
		t.Errorf("code %d", code)
	}
	ev := r.read("events.jsonl")
	if len(ev) != 3 || ev[0]["event"] != "prompt" || ev[1]["event"] != "prompt" || ev[2]["event"] != "done" || ev[2]["reason"] != "exit" {
		t.Fatalf("events %v", ev)
	}
	for i, e := range ev {
		if e["ready_seen"] != true || e["stopped_seen"] != (i == 2) { // notified after ready; stopped before done
			t.Errorf("event %d: ready %v stopped %v", i, e["ready_seen"], e["stopped_seen"])
		}
	}
	starts := r.read("starts.jsonl")
	if len(starts) != 1 { // not started again for the second prompt
		t.Fatalf("starts %v", starts)
	}
	argv, _ := json.Marshal(starts[0]["argv"])
	if starts[0]["token_file_readable"] != true || starts[0]["has_token"] != false || strings.Contains(string(argv), tokenText) {
		t.Errorf("start %v", starts[0])
	}
	if strings.Contains(errOut, tokenText) {
		t.Error("token in the log")
	}
}

func TestTunnelStoppedWhenUnpublishedAndStartedAgain(t *testing.T) {
	t.Parallel()
	script := "import getpass, time; a = getpass.getpass('Password: '); time.sleep(4); b = getpass.getpass('PIN: ');" +
		" print('ok' if (a, b) == ('p1', '1234') else 'ng')"
	r := startCF(t, cfOpts{opts: []string{"--unpublish-after", "1s", "--close-grace", "200ms"}}, "python3", "-c", script)
	first := r.waitEvent(1)[0]["url"].(string)
	b := r.browser(first, email)
	b.open()
	b.answer("p1")
	second := r.waitEvent(2)[1]
	if second["url"] == first || second["stopped_seen"] != true { // a new URL, after the first tunnel stopped
		t.Fatalf("second prompt %v", second)
	}
	b2 := r.browser(second["url"].(string), email)
	b2.open()
	b2.answer("1234")
	b2.waitDone()
	if code, _, _ := r.wait(30 * time.Second); code != 0 {
		t.Errorf("code %d", code)
	}
	if starts, stops := r.read("starts.jsonl"), r.read("stops.jsonl"); len(starts) != 2 || len(stops) != 2 {
		t.Errorf("%d starts, %d stops", len(starts), len(stops))
	}
}

func TestTunnelCookieIsSecureOnHTTPS(t *testing.T) {
	t.Parallel()
	r := startCF(t, cfOpts{opts: []string{"--input-timeout", "3s"}}, "sudo", "-k", "id")
	b := r.browser(r.waitEvent(1)[0]["url"].(string), email)
	b.request("GET", "", nil, "")
	if _, _, h := b.request("POST", "/session", nil, ""); !strings.Contains(h.Get("Set-Cookie"), "Secure") {
		t.Errorf("Set-Cookie %q", h.Get("Set-Cookie"))
	}
	r.wait(30 * time.Second)
}

// assertPublishFailed checks that askpw stopped with 124 and notified only done (no URL).
func assertPublishFailed(t *testing.T, r *cfRun) string {
	t.Helper()
	code, _, errOut := r.wait(30 * time.Second)
	ev := r.read("events.jsonl")
	if code != 124 || len(ev) != 1 || ev[0]["event"] != "done" || ev[0]["reason"] != "publish_failed" {
		t.Errorf("code %d, events %v, err %q", code, ev, errOut)
	}
	return errOut
}

func TestTunnelCloudflaredExits(t *testing.T) {
	t.Parallel()
	errOut := assertPublishFailed(t, startCF(t, cfOpts{mode: "fail"}, "sudo", "-k", "id"))
	if !strings.Contains(errOut, "cloudflared exited before connecting") ||
		!strings.Contains(errOut, "cloudflared: ERR failed to connect: fake reason") { // the log is shown on failure
		t.Errorf("err %q", errOut)
	}
}

func TestTunnelCloudflaredNeverReady(t *testing.T) {
	t.Parallel()
	r := startCF(t, cfOpts{mode: "never", opts: []string{"--publish-timeout", "1s"}}, "sudo", "-k", "id")
	if errOut := assertPublishFailed(t, r); !strings.Contains(errOut, "did not connect within 1s") {
		t.Errorf("err %q", errOut)
	}
	if _, err := os.Stat(filepath.Join(r.dir, "stopped")); err != nil {
		t.Error("cloudflared was not stopped")
	}
}

func TestTunnelMissingToken(t *testing.T) {
	t.Parallel()
	r := startCF(t, cfOpts{noToken: true}, "sudo", "-k", "id")
	code, _, errOut := r.wait(10 * time.Second) // checked before the command starts
	if code != 125 || !strings.Contains(errOut, "no tunnel token") || len(r.read("events.jsonl")) != 0 {
		t.Errorf("code %d, err %q", code, errOut)
	}
}

func TestTunnelNoPromptNoTunnel(t *testing.T) {
	t.Parallel()
	r := startCF(t, cfOpts{}, "true")
	code, _, _ := r.wait(10 * time.Second)
	ev := r.read("events.jsonl")
	if code != 0 || len(r.read("starts.jsonl")) != 0 || len(ev) != 1 || ev[0]["event"] != "done" {
		t.Errorf("code %d, events %v", code, ev)
	}
}

func TestTunnelSignalCleansUp(t *testing.T) {
	t.Parallel()
	r := startCF(t, cfOpts{}, "sudo", "-k", "id")
	r.waitEvent(1)
	r.cmd.Process.Signal(syscall.SIGTERM) // systemd stopping, or a cron timeout
	code, _, errOut := r.wait(30 * time.Second)
	if code != 128+15 || !strings.Contains(errOut, "received SIGTERM") {
		t.Errorf("code %d, err %q", code, errOut)
	}
	ev := r.read("events.jsonl")
	if d := ev[len(ev)-1]; d["event"] != "done" || d["reason"] != "signal" || d["stopped_seen"] != true {
		t.Errorf("done %v", d)
	}
}

func TestTunnelSettingsRequired(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		env  []string
		args []string
		err  string
	}{
		{"no public_url", nil, []string{"run", "--publish", "cloudflared", "--", "true"}, "public_url"},
		{"http public_url", nil, []string{"run", "--publish", "cloudflared", "--public-url", "http://x.example", "--", "true"}, "https://"},
		{"no [access]", nil, []string{"run", "--publish", "cloudflared", "--public-url", public, "--", "true"}, "askpw cloudflare up"},
		{"no cloudflared", []string{"ASKPW_ACCESS_TEAM_DOMAIN=" + teamDomain, "ASKPW_ACCESS_AUD=" + aud, "ASKPW_ACCESS_EMAILS=" + email, "TUNNEL_TOKEN=x"},
			[]string{"run", "--publish", "cloudflared", "--public-url", public, "--cloudflared", "/nonexistent/cloudflared", "--", "true"}, "cloudflared not found"},
	} {
		code, _, errOut := startEnv(t, append(baseEnv(t), c.env...), c.args...).wait(10 * time.Second)
		if code != 125 || !strings.Contains(errOut, c.err) {
			t.Errorf("%s: code %d, err %q", c.name, code, errOut)
		}
	}
}

// --- More cases ---

func TestTunnelAccessJWT(t *testing.T) {
	t.Parallel()
	r := startCF(t, cfOpts{opts: []string{"--input-timeout", "5s"}}, "sudo", "-k", "id")
	url := r.waitEvent(1)[0]["url"].(string)
	if st, _, _ := r.browser(url, "").request("GET", "", nil, ""); st != 403 {
		t.Errorf("no JWT: %d", st)
	}
	if st, _, _ := r.browser(url, "other@example.test").request("GET", "", nil, ""); st != 403 {
		t.Errorf("email not allowed: %d", st)
	}
	if st := r.browser(url, strings.ToUpper(email)).open(); st != 204 {
		t.Errorf("allowed: %d", st)
	}
	r.wait(30 * time.Second)
}

func TestTunnelAccessCertsUnavailable(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	r := startCF(t, cfOpts{certsURL: srv.URL}, "sudo", "-k", "id")
	assertPublishFailed(t, r)
	if len(r.read("starts.jsonl")) != 0 {
		t.Error("cloudflared started without the keys")
	}
}

func TestTunnelSecondJobOnSamePort(t *testing.T) {
	t.Parallel()
	first := startCF(t, cfOpts{}, "sudo", "-k", "id")
	url := first.waitEvent(1)[0]["url"].(string)
	second := startCF(t, cfOpts{port: first.port}, "sudo", "-k", "id")
	if errOut := assertPublishFailed(t, second); !strings.Contains(errOut, "cannot listen") {
		t.Errorf("err %q", errOut)
	}
	if len(second.read("starts.jsonl")) != 0 {
		t.Error("the second job started cloudflared")
	}
	b := first.browser(url, email) // the first job is not affected
	b.open()
	b.answer(password)
	if code, out, _ := first.wait(30 * time.Second); code != 0 || !strings.Contains(out, "uid=0") {
		t.Errorf("first job: code %d", code)
	}
}

func TestTunnelCloudflaredDies(t *testing.T) {
	t.Parallel()
	r := startCF(t, cfOpts{mode: "die"}, "sudo", "-k", "id")
	code, _, errOut := r.wait(30 * time.Second)
	ev := r.read("events.jsonl")
	if code != 124 || ev[len(ev)-1]["reason"] != "publish_failed" ||
		!strings.Contains(errOut, "cloudflared exited unexpectedly") || !strings.Contains(errOut, "connection lost") {
		t.Errorf("code %d, events %v, err %q", code, ev, errOut)
	}
}
