package notify

import (
	"bytes"
	"encoding/json"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// script writes an executable shell script into a directory whose name has a space.
func script(t *testing.T, body string) (path, out string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "with space")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	out = filepath.Join(dir, "out")
	path = filepath.Join(dir, "notify cmd.sh")
	src := "#!/bin/sh\nOUT='" + out + "'\n" + body
	if err := os.WriteFile(path, []byte(src), 0o755); err != nil {
		t.Fatal(err)
	}
	return path, out
}

func captureLog(t *testing.T) *bytes.Buffer {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &buf
}

func lines(t *testing.T, path string) []map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var evs []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var ev map[string]any
		if err := json.Unmarshal([]byte(l), &ev); err != nil {
			t.Fatalf("%q: %v", l, err)
		}
		evs = append(evs, ev)
	}
	return evs
}

func TestOrderFieldsArgsEnv(t *testing.T) {
	t.Setenv("NOTIFY_TEST_VAR", "kept")
	t.Setenv("TUNNEL_TOKEN", "secret")
	t.Setenv("CLOUDFLARE_API_TOKEN", "secret")
	// Each run appends: the JSON from stdin, then argc and the env check, as one JSON line.
	path, out := script(t, `body=$(cat)
sleep 0.05
printf '%s\n' "$body" | sed "s/}\$/,\"argc\":$#,\"var\":\"$NOTIFY_TEST_VAR\",\"tok\":\"${TUNNEL_TOKEN:-}${CLOUDFLARE_API_TOKEN:-}\"}/" >> "$OUT"
`)
	n := New(path, 5*time.Second, map[string]any{"session": "a1b2c3d4", "label": "job", "host": "h"})
	for i := 1; i <= 5; i++ {
		n.Send("prompt", map[string]any{"count": i})
	}
	n.Send("done", map[string]any{"code": 0, "reason": "exit"})
	n.Close()

	evs := lines(t, out)
	if len(evs) != 6 {
		t.Fatalf("got %d events, want 6", len(evs))
	}
	for i, ev := range evs[:5] {
		if ev["event"] != "prompt" || ev["count"] != float64(i+1) {
			t.Fatalf("event %d out of order: %v", i, ev)
		}
	}
	last := evs[5]
	if last["event"] != "done" || last["version"] != float64(1) || last["session"] != "a1b2c3d4" ||
		last["label"] != "job" || last["host"] != "h" || last["reason"] != "exit" {
		t.Fatalf("done event: %v", last)
	}
	if _, err := time.Parse(time.RFC3339, last["time"].(string)); err != nil {
		t.Fatal(err)
	}
	if last["argc"] != float64(0) || last["var"] != "kept" || last["tok"] != "" {
		t.Fatalf("argc/env: %v", last)
	}
}

func TestTimeoutAndFailureOnlyLog(t *testing.T) {
	buf := captureLog(t)
	path, out := script(t, `ev=$(cat)
case "$ev" in
  *'"slow"'*) exec sleep 30 ;;
  *'"fail"'*) exit 3 ;;
esac
echo "$ev" >> "$OUT"
`)
	n := New(path, 300*time.Millisecond, nil)
	start := time.Now()
	n.Send("slow", nil)
	n.Send("fail", nil)
	n.Send("done", nil)
	n.Close()
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("Close took %v; the slow command was not stopped", d)
	}
	evs := lines(t, out)
	if len(evs) != 1 || evs[0]["event"] != "done" {
		t.Fatalf("events after failures: %v", evs)
	}
	l := buf.String()
	if !strings.Contains(l, "did not finish within 300ms") || !strings.Contains(l, "failed (fail)") {
		t.Fatalf("log: %q", l)
	}
}

func TestMissingCommandOnlyLogs(t *testing.T) {
	buf := captureLog(t)
	n := New(filepath.Join(t.TempDir(), "missing"), time.Second, nil)
	n.Send("prompt", nil)
	n.Close()
	if !strings.Contains(buf.String(), "failed (prompt)") {
		t.Fatalf("log: %q", buf.String())
	}
}

func TestNil(t *testing.T) {
	n := New("", time.Second, nil)
	if n != nil {
		t.Fatal("New with empty path should return nil")
	}
	n.Send("prompt", nil)
	n.Close()
}

func TestTimeoutStopsWhatTheCommandStarted(t *testing.T) {
	captureLog(t)
	pidFile := filepath.Join(t.TempDir(), "pid")
	path, _ := script(t, `cat >/dev/null
sleep 30 &
echo $! > `+pidFile+`
wait
`)
	n := New(path, 300*time.Millisecond, nil)
	n.Send("slow", nil)
	n.Close()
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid := strings.TrimSpace(string(b))
	time.Sleep(200 * time.Millisecond)
	// A killed orphan may stay a zombie (state Z) where nothing reaps it; that counts as stopped.
	if st, err := os.ReadFile("/proc/" + pid + "/stat"); err == nil && !strings.Contains(string(st), ") Z ") {
		exec.Command("kill", "-9", pid).Run()
		t.Error("the command's child is still running after the timeout")
	}
}
