package e2e

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/s8a-uk/web-askpass/internal/cloudflare/cftest"
)

// "askpw cloudflare up", then status, then "askpw run" with the files up wrote, then down,
// against the in-memory Cloudflare API.
func TestCloudflareUpStatusRunDown(t *testing.T) {
	t.Parallel()
	api := cftest.New()
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	env := append(baseEnv(t), "CLOUDFLARE_API_TOKEN="+cftest.APIToken, "ASKPW_CLOUDFLARE_API_URL="+srv.URL)
	dir := filepath.Join(strings.TrimPrefix(env[0], "XDG_CONFIG_HOME="), "askpw")
	askpw := func(args ...string) (int, string, string) {
		t.Helper()
		return startEnv(t, env, args...).wait(30 * time.Second)
	}

	code, out, errOut := askpw("cloudflare", "up", "--hostname", "ask.example.com", "--access-email", "me@example.com", "--tunnel-name", "askpw-e2e")
	if code != 0 || !strings.Contains(out, "wrote") {
		t.Fatalf("up: code %d\n%s%s", code, out, errOut)
	}
	cfg, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil || !strings.Contains(string(cfg), `public_url = "https://ask.example.com"`) {
		t.Fatalf("config.toml: %v\n%s", err, cfg)
	}
	if st, err := os.Stat(filepath.Join(dir, "tunnel-token")); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("tunnel-token: %v", err)
	}
	if strings.Contains(out+errOut, cftest.APIToken) || strings.Contains(out+errOut, cftest.TunnelToken) {
		t.Error("a token in the output")
	}

	if code, out, errOut := askpw("cloudflare", "status"); code != 0 || !strings.Contains(out, "(matches Cloudflare)") {
		t.Errorf("status: code %d\n%s%s", code, out, errOut)
	}

	// The files up wrote are accepted by run (no prompt, so cloudflared is not started).
	if code, _, errOut := askpw("run", "--cloudflared", "true", "--", "true"); code != 0 {
		t.Errorf("run: code %d\n%s", code, errOut)
	}

	if code, out, errOut := askpw("cloudflare", "down"); code != 0 {
		t.Fatalf("down: code %d\n%s%s", code, out, errOut)
	}
	if len(api.Tunnels)+len(api.Records)+len(api.Apps)+len(api.Policies) != 0 {
		t.Errorf("left on Cloudflare: %d tunnels, %d records, %d apps, %d policies", len(api.Tunnels), len(api.Records), len(api.Apps), len(api.Policies))
	}
	if _, err := os.Stat(filepath.Join(dir, "tunnel-token")); err == nil {
		t.Error("tunnel-token not removed")
	}
}

func TestCloudflareExitCodes(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(cftest.New())
	t.Cleanup(srv.Close)
	for _, c := range []struct {
		name string
		env  []string
		args []string
		code int
	}{
		{"no action", nil, []string{"cloudflare"}, 2},
		{"unknown action", nil, []string{"cloudflare", "start"}, 2},
		{"up-only option", nil, []string{"cloudflare", "down", "--hostname", "a.example.com", "--port", "3000"}, 2},
		{"no API token", nil, []string{"cloudflare", "status", "--hostname", "ask.example.com"}, 1},
		{"wrong API token", []string{"CLOUDFLARE_API_TOKEN=wrong", "ASKPW_CLOUDFLARE_API_URL=" + srv.URL}, []string{"cloudflare", "status", "--hostname", "ask.example.com"}, 1},
		{"help", nil, []string{"cloudflare", "-h"}, 0},
	} {
		if code, _, errOut := startEnv(t, append(baseEnv(t), c.env...), c.args...).wait(30 * time.Second); code != c.code {
			t.Errorf("%s: code %d, want %d\n%s", c.name, code, c.code, errOut)
		}
	}
}
