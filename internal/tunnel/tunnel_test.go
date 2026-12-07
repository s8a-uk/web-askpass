package tunnel

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fake writes a wrapper around test/fakecloudflared (cloudflared only gets PATH and HOME,
// so the mode and log directory are baked into the wrapper). It returns the wrapper,
// a private token file and the log directory.
func fake(t *testing.T, mode string) (bin, tokenFile, logDir string) {
	t.Helper()
	py, err := filepath.Abs("../../test/fakecloudflared/fake_cloudflared.py")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	logDir = filepath.Join(dir, "log")
	if err := os.Mkdir(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	bin = filepath.Join(dir, "cloudflared")
	src := fmt.Sprintf("#!/bin/sh\nexport FAKE_CF_MODE=%s FAKE_CF_LOG='%s'\nexec python3 '%s' \"$@\"\n", mode, logDir, py)
	if err := os.WriteFile(bin, []byte(src), 0o755); err != nil {
		t.Fatal(err)
	}
	tokenFile = filepath.Join(dir, "tunnel-token")
	if err := os.WriteFile(tokenFile, []byte("dummy"), 0o600); err != nil {
		t.Fatal(err)
	}
	return bin, tokenFile, logDir
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func waitFor(t *testing.T, p string, d time.Duration) {
	t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if exists(p) {
			return
		}
	}
	t.Fatalf("%s did not appear within %v", filepath.Base(p), d)
}

type startRec struct {
	Argv              []string
	HasToken          bool `json:"has_token"`
	TokenFile         string
	TokenFileReadable bool `json:"token_file_readable"`
}

func starts(t *testing.T, logDir string) []startRec {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(logDir, "starts.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var out []startRec
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var r startRec
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func TestStartReadyAndStop(t *testing.T) {
	bin, tok, logDir := fake(t, "ok")
	t.Setenv("TUNNEL_TOKEN", "should-not-be-passed")
	tun, err := Start(context.Background(), bin, tok, 10*time.Second)
	if err != nil {
		t.Fatal(err, tun.LastLog())
	}
	if !exists(filepath.Join(logDir, "ready")) {
		t.Fatal("Start returned before /ready")
	}
	rec := starts(t, logDir)
	if len(rec) != 1 || !rec[0].TokenFileReadable || rec[0].HasToken {
		t.Fatalf("start record: %+v", rec)
	}
	i := slices.Index(rec[0].Argv, "run")
	if i < 0 || slices.Index(rec[0].Argv, "--metrics") > i || !slices.Contains(rec[0].Argv[i:], "--token-file") {
		t.Fatalf("argv: %v", rec[0].Argv)
	}
	tun.Stop()
	if !exists(filepath.Join(logDir, "stopped")) {
		t.Fatal("cloudflared did not get SIGTERM")
	}
	select {
	case <-tun.Exited():
		t.Fatal("Exited fired after Stop")
	default:
	}
	tun.Stop() // twice is fine
}

func TestTokenFromEnv(t *testing.T) {
	bin, tok, logDir := fake(t, "ok")
	os.Remove(tok)
	t.Setenv("TUNNEL_TOKEN", "from-env")
	tun, err := Start(context.Background(), bin, tok, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	tun.Stop()
	rec := starts(t, logDir)
	if !rec[0].HasToken || slices.Contains(rec[0].Argv, "--token-file") {
		t.Fatalf("start record: %+v", rec[0])
	}
}

func TestExitsImmediately(t *testing.T) {
	bin, tok, _ := fake(t, "fail")
	tun, err := Start(context.Background(), bin, tok, 10*time.Second)
	if err == nil || !strings.Contains(err.Error(), "exited") {
		t.Fatalf("err = %v", err)
	}
	if l := tun.LastLog(); len(l) != 1 || !strings.Contains(l[0], "ERR failed to connect") {
		t.Fatalf("LastLog = %q", l)
	}
}

func TestNeverConnects(t *testing.T) {
	bin, tok, logDir := fake(t, "never")
	start := time.Now()
	tun, err := Start(context.Background(), bin, tok, time.Second)
	if err == nil || !strings.Contains(err.Error(), "did not connect") {
		t.Fatalf("err = %v", err)
	}
	if d := time.Since(start); d < time.Second || d > 5*time.Second {
		t.Fatalf("gave up after %v", d)
	}
	if !exists(filepath.Join(logDir, "stopped")) {
		t.Fatal("cloudflared was left running")
	}
	tun.Stop()
}

func TestDiesAfterConnecting(t *testing.T) {
	bin, tok, _ := fake(t, "die")
	tun, err := Start(context.Background(), bin, tok, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer tun.Stop()
	select {
	case <-tun.Exited():
	case <-time.After(5 * time.Second):
		t.Fatal("Exited did not fire")
	}
	if l := tun.LastLog(); len(l) == 0 || !strings.Contains(l[len(l)-1], "connection lost") {
		t.Fatalf("LastLog = %q", l)
	}
}

func TestNotFound(t *testing.T) {
	_, err := Start(context.Background(), filepath.Join(t.TempDir(), "nope"), "x", time.Second)
	if err == nil {
		t.Fatal("started a missing binary")
	}
	var tun *Tunnel
	tun.Stop()
	if tun.LastLog() != nil {
		t.Fatal("nil LastLog")
	}
}

// TestPdeathsig kills a process that started cloudflared and checks that cloudflared gets SIGTERM.
func TestPdeathsig(t *testing.T) {
	bin, tok, logDir := fake(t, "ok")
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
	cmd.Env = append(os.Environ(), "TUNNEL_HELPER_BIN="+bin, "TUNNEL_HELPER_TOKEN="+tok)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(out)
	for sc.Scan() && sc.Text() != "up" {
	}
	time.Sleep(500 * time.Millisecond) // give the Go runtime time to reuse threads, as in real use
	cmd.Process.Kill()
	cmd.Wait()
	waitFor(t, filepath.Join(logDir, "stopped"), 5*time.Second)
}

func TestHelperProcess(t *testing.T) {
	bin := os.Getenv("TUNNEL_HELPER_BIN")
	if bin == "" {
		t.Skip("helper for TestPdeathsig")
	}
	if _, err := Start(context.Background(), bin, os.Getenv("TUNNEL_HELPER_TOKEN"), 10*time.Second); err != nil {
		fmt.Println("error:", err)
		os.Exit(1)
	}
	fmt.Println("up")
	select {}
}

func TestCheck(t *testing.T) {
	bin, tok, _ := fake(t, "ok")
	t.Setenv("TUNNEL_TOKEN", "")
	os.Unsetenv("TUNNEL_TOKEN")
	if err := Check(bin, tok); err != nil {
		t.Fatal(err)
	}
	if err := Check(filepath.Join(t.TempDir(), "nope"), tok); err == nil {
		t.Fatal("missing cloudflared passed")
	}
	os.Chmod(tok, 0o640)
	if err := Check(bin, tok); err == nil {
		t.Fatal("group-readable token passed")
	}
	os.Remove(tok)
	if err := Check(bin, tok); err == nil {
		t.Fatal("missing token passed")
	}
	t.Setenv("TUNNEL_TOKEN", "x")
	if err := Check(bin, tok); err != nil {
		t.Fatal(err)
	}
}

func TestLineBuf(t *testing.T) {
	var b lineBuf
	for i := range 25 {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	b.Write([]byte("part"))
	b.Write([]byte("ial"))
	l := b.last()
	if len(l) != 20 || l[0] != "line 6" || l[19] != "partial" {
		t.Fatalf("last = %q", l)
	}
}

func TestStartCanceledDoesNotRunCloudflared(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	marker := filepath.Join(t.TempDir(), "ran")
	script := filepath.Join(t.TempDir(), "cloudflared")
	os.WriteFile(script, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o700)
	tun, err := Start(ctx, script, filepath.Join(t.TempDir(), "none"), time.Second)
	if err == nil || tun != nil {
		t.Fatalf("Start: %v, %v", tun, err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("cloudflared was started")
	}
}
