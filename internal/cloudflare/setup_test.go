package cloudflare

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/s8a-uk/web-askpass/internal/cloudflare/cftest"
	"github.com/s8a-uk/web-askpass/internal/config"
	"github.com/s8a-uk/web-askpass/internal/msg"
)

type env struct {
	f   *cftest.API
	c   *Client
	out *bytes.Buffer
	cfg config.Config
}

func setup(t *testing.T) *env {
	t.Helper()
	msg.SetLang("en")
	f := cftest.New()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	out := &bytes.Buffer{}
	vars := map[string]string{"CLOUDFLARE_API_TOKEN": cftest.APIToken, "ASKPW_CLOUDFLARE_API_URL": srv.URL + "/"}
	c, err := NewClient(func(k string) string { return vars[k] }, "test", out)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "askpw")
	cfg := config.Config{Lang: "en", Port: 2525, PublicURL: "https://ask.example.com", Publish: "none",
		Cloudflare: config.Cloudflare{TunnelName: "askpw-test"}, Access: config.Access{Emails: []string{"me@example.com"}},
		Dir: dir, Path: filepath.Join(dir, "config.toml")}
	return &env{f, c, out, cfg}
}

// A list longer than one page is read to the end: the policy is found on the second page, not made again.
func TestUpFindsPolicyOnLaterPage(t *testing.T) {
	e := setup(t)
	name := (&state{host: "ask.example.com"}).name()
	e.f.Policies["pol1"] = map[string]any{"id": "pol1", "name": "other 1"}
	e.f.Policies["pol2"] = map[string]any{"id": "pol2", "name": "other 2"}
	e.f.Policies["pol3"] = map[string]any{"id": "pol3", "name": name}
	if err := Up(e.c, e.cfg); err != nil {
		t.Fatal(err)
	}
	if len(e.f.Policies) != 3 || e.f.Index("PUT /accounts/acc1/access/policies/pol3") < 0 {
		t.Errorf("policies %v, calls %v", len(e.f.Policies), e.f.Calls)
	}
}

func (e *env) noSecrets(t *testing.T) {
	t.Helper()
	if s := e.out.String(); strings.Contains(s, cftest.APIToken) || strings.Contains(s, cftest.TunnelToken) {
		t.Errorf("output contains a secret:\n%s", s)
	}
}

func TestNewClientNeedsToken(t *testing.T) {
	if _, err := NewClient(func(string) string { return "" }, "test", io.Discard); err == nil {
		t.Fatal("no error without CLOUDFLARE_API_TOKEN")
	}
	env := map[string]string{"CLOUDFLARE_API_TOKEN": "t", "CLOUDFLARE_ACCOUNT_ID": "../zones/x"}
	if _, err := NewClient(func(k string) string { return env[k] }, "test", io.Discard); err == nil {
		t.Fatal("no error for an account ID that is not one")
	}
}

func TestUpNew(t *testing.T) {
	e := setup(t)
	if err := Up(e.c, e.cfg); err != nil {
		t.Fatal(err)
	}
	e.noSecrets(t)
	f := e.f
	if len(f.Tunnels) != 1 || len(f.Records) != 1 || len(f.Idps) != 1 || len(f.Policies) != 1 || len(f.Apps) != 1 {
		t.Fatalf("objects: %d tunnels, %d records, %d idps, %d policies, %d apps", len(f.Tunnels), len(f.Records), len(f.Idps), len(f.Policies), len(f.Apps))
	}
	var tun, rec, app map[string]any
	for _, v := range f.Tunnels {
		tun = v
	}
	for _, v := range f.Records {
		rec = v
	}
	for _, v := range f.Apps {
		app = v
	}
	if rec["content"] != tun["id"].(string)+".cfargotunnel.com" || rec["type"] != "CNAME" || rec["proxied"] != true {
		t.Errorf("record %v", rec)
	}
	ing := tun["config"].(map[string]any)["ingress"].([]any)
	if ing[0].(map[string]any)["service"] != "http://127.0.0.1:2525" || ing[1].(map[string]any)["service"] != "http_status:404" {
		t.Errorf("ingress %v", ing)
	}
	if app["domain"] != "ask.example.com" || app["type"] != "self_hosted" || len(app["allowed_idps"].([]any)) != 1 {
		t.Errorf("app %v", app)
	}
	// Access before DNS: the host name never points to the tunnel unprotected.
	if a, d := f.Index("POST /accounts/acc1/access/apps"), f.Index("POST /zones/zone1/dns_records"); a < 0 || d < a {
		t.Errorf("app created at %d, DNS at %d: %v", a, d, f.Calls)
	}

	tok := filepath.Join(e.cfg.Dir, "tunnel-token")
	st, err := os.Stat(tok)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("tunnel-token: %v %v", st, err)
	}
	if b, _ := os.ReadFile(tok); string(b) != cftest.TunnelToken {
		t.Errorf("tunnel-token = %q", b)
	}
	st, err = os.Stat(e.cfg.Path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("config: %v %v", st, err)
	}
	// The new file loads and has the values from Cloudflare.
	got, _, err := config.Load("run", []string{"--config", e.cfg.Path, "--", "true"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Publish != "cloudflared" || got.Access.TeamDomain != "team.cloudflareaccess.com" || got.Access.Aud != app["aud"] ||
		!slices.Equal(got.Access.Emails, []string{"me@example.com"}) || got.Cloudflare.TunnelName != "askpw-test" {
		t.Errorf("loaded %+v", got)
	}
	if !strings.Contains(e.out.String(), "created the config file") {
		t.Errorf("output:\n%s", e.out)
	}
}

func TestUpAgain(t *testing.T) {
	e := setup(t)
	if err := Up(e.c, e.cfg); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(e.cfg.Path)
	e.out.Reset()
	e.f.Calls = nil
	// Second run: same objects, the emails change, the existing config file is not rewritten.
	e.cfg.Access.Emails = []string{"me@example.com", "you@example.com"}
	if err := Up(e.c, e.cfg); err != nil {
		t.Fatal(err)
	}
	f := e.f
	if len(f.Tunnels) != 1 || len(f.Records) != 1 || len(f.Idps) != 1 || len(f.Policies) != 1 || len(f.Apps) != 1 {
		t.Fatalf("objects changed: %v", f.Calls)
	}
	if f.Index("POST") >= 0 {
		t.Errorf("created something again: %v", f.Calls)
	}
	for _, p := range f.Policies {
		if n := len(p["include"].([]any)); n != 2 {
			t.Errorf("policy has %d emails", n)
		}
	}
	if after, _ := os.ReadFile(e.cfg.Path); !bytes.Equal(before, after) {
		t.Error("config file rewritten")
	}
	out := e.out.String()
	if !strings.Contains(out, "add or fix these lines") || !strings.Contains(out, `emails = ["me@example.com", "you@example.com"]`) ||
		!strings.Contains(out, "[access]") || strings.Contains(out, "aud =") || strings.Contains(out, "port =") {
		t.Errorf("output:\n%s", out)
	}

	// Third run with the same values: nothing to change in the file.
	e.out.Reset()
	e.cfg.Access.Emails = []string{"me@example.com"}
	if err := Up(e.c, e.cfg); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.out.String(), "needs no changes") {
		t.Errorf("output:\n%s", e.out)
	}
	e.noSecrets(t)
}

func TestUpExistingFileShowsLines(t *testing.T) {
	e := setup(t)
	os.MkdirAll(e.cfg.Dir, 0o700)
	os.WriteFile(e.cfg.Path, []byte("# mine\nlang = \"en\"\nport = 2525\n"), 0o600)
	if err := Up(e.c, e.cfg); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(e.cfg.Path); string(b) != "# mine\nlang = \"en\"\nport = 2525\n" {
		t.Errorf("config file changed: %q", b)
	}
	out := e.out.String()
	for _, want := range []string{`publish = "cloudflared"`, `public_url = "https://ask.example.com"`, `team_domain = "team.cloudflareaccess.com"`, `aud = "aud-`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "port = ") || strings.Contains(out, "lang") {
		t.Errorf("shows unchanged lines:\n%s", out)
	}
}

func TestUpUsesExistingTunnel(t *testing.T) {
	e := setup(t)
	e.f.Tunnels["t0"] = map[string]any{"id": "t0", "name": "askpw-test", "status": "down"}
	if err := Up(e.c, e.cfg); err != nil {
		t.Fatal(err)
	}
	if len(e.f.Tunnels) != 1 || e.f.Index("POST /accounts/acc1/cfd_tunnel") >= 0 {
		t.Errorf("created a tunnel: %v", e.f.Calls)
	}
	for _, r := range e.f.Records {
		if r["content"] != "t0.cfargotunnel.com" {
			t.Errorf("record %v", r)
		}
	}
}

func TestUpStops(t *testing.T) {
	for _, tc := range []struct {
		name  string
		prep  func(e *env)
		wantS string
	}{
		{"dns points elsewhere", func(e *env) {
			e.f.Records["r0"] = map[string]any{"id": "r0", "name": "ask.example.com", "type": "A", "content": "192.0.2.1"}
		}, "192.0.2.1"},
		{"no zero trust", func(e *env) { e.f.Org = false }, "Zero Trust"},
		{"tunnel in use elsewhere", func(e *env) {
			e.f.Tunnels["t0"] = map[string]any{"id": "t0", "name": "askpw-test", "status": "healthy"}
		}, "--tunnel-name"},
		{"app with another name", func(e *env) {
			e.f.Apps["a0"] = map[string]any{"id": "a0", "name": "mine", "domain": "ask.example.com", "aud": "x"}
		}, "mine"},
		{"no zone", func(e *env) { e.cfg.PublicURL = "https://ask.example.net" }, "no zone"},
		{"no emails", func(e *env) { e.cfg.Access.Emails = nil }, "access-email"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			tc.prep(e)
			err := Up(e.c, e.cfg)
			if err == nil || !strings.Contains(err.Error(), tc.wantS) {
				t.Fatalf("err = %v", err)
			}
			if e.f.Index("POST") >= 0 || e.f.Index("PUT") >= 0 {
				t.Errorf("changed something: %v", e.f.Calls)
			}
			if _, err := os.Stat(e.cfg.Dir); err == nil {
				t.Error("wrote files")
			}
		})
	}
}

func TestAPIError(t *testing.T) {
	e := setup(t)
	e.c.token = "wrong"
	err := Up(e.c, e.cfg)
	if err == nil || !strings.Contains(err.Error(), "10000 Authentication error") || !strings.Contains(err.Error(), "GET /zones") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "wrong") {
		t.Error("error contains the token")
	}
}

func TestStatus(t *testing.T) {
	e := setup(t)
	if err := Status(e.c, e.cfg); err != nil {
		t.Fatal(err)
	}
	if out := e.out.String(); !strings.Contains(out, "tunnel: none") || !strings.Contains(out, "tunnel-token: none") ||
		!strings.Contains(out, "config file: "+e.cfg.Path+" (none)") {
		t.Errorf("before up:\n%s", out)
	}
	if err := Up(e.c, e.cfg); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := config.Load("cloudflare status", []string{"--config", e.cfg.Path}, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.out.Reset()
	if err := Status(e.c, cfg); err != nil {
		t.Fatal(err)
	}
	out := e.out.String()
	for _, want := range []string{"(inactive)", "CNAME tun", "allowed: me@example.com", "tunnel-token: " + e.cfg.Dir, "(matches Cloudflare)"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}

	// A rule added by hand in the dashboard: status reports it, and up removes it.
	for _, p := range e.f.Policies {
		p["include"] = append(p["include"].([]any), map[string]any{"everyone": map[string]any{}})
	}
	e.out.Reset()
	if err := Status(e.c, cfg); err != nil {
		t.Fatal(err)
	}
	if out := e.out.String(); !strings.Contains(out, "rules askpw did not set") || !strings.Contains(out, "does not match Cloudflare") {
		t.Errorf("hand-edited policy:\n%s", out)
	}
	if err := Up(e.c, e.cfg); err != nil {
		t.Fatal(err)
	}
	for _, p := range e.f.Policies {
		if n := len(p["include"].([]any)); n != 1 {
			t.Errorf("policy has %d rules after up", n)
		}
	}

	// Another policy added to the application in the dashboard.
	for _, a := range e.f.Apps {
		a["policies"] = append(a["policies"].([]any), map[string]any{"id": "bypass"})
	}
	e.out.Reset()
	if err := Status(e.c, cfg); err != nil {
		t.Fatal(err)
	}
	if out := e.out.String(); !strings.Contains(out, "policies askpw did not set") || !strings.Contains(out, "does not match Cloudflare") {
		t.Errorf("application with another policy:\n%s", out)
	}
	if err := Up(e.c, e.cfg); err != nil {
		t.Fatal(err)
	}

	// Options do not change what status compares: it reads the config file itself.
	cfg.Access.Emails = []string{"other@example.com"}
	e.out.Reset()
	if err := Status(e.c, cfg); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.out.String(), "(matches Cloudflare)") {
		t.Errorf("status used the options:\n%s", e.out)
	}
	e.noSecrets(t)
}

// Only a missing Zero Trust organization lets down skip Access; another error (no permission) stops it.
func TestDownStopsOnAccessError(t *testing.T) {
	e := setup(t)
	if err := Up(e.c, e.cfg); err != nil {
		t.Fatal(err)
	}
	if !noOrganization(&apiError{status: 404}) || noOrganization(&apiError{status: 403}) || noOrganization(&apiError{status: 0}) {
		t.Fatal("noOrganization")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/access/organizations") {
			w.WriteHeader(403)
			w.Write([]byte(`{"success":false,"errors":[{"code":10000,"message":"Authentication error"}]}`))
			return
		}
		e.f.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	c, _ := NewClient(func(k string) string {
		return map[string]string{"CLOUDFLARE_API_TOKEN": cftest.APIToken, "ASKPW_CLOUDFLARE_API_URL": srv.URL + "/"}[k]
	}, "test", e.out)
	if err := Down(c, e.cfg); err == nil {
		t.Error("down succeeded without reading Access")
	}
	if len(e.f.Apps) != 1 {
		t.Errorf("apps left: %d", len(e.f.Apps))
	}
}

func TestDown(t *testing.T) {
	e := setup(t)
	pin := map[string]any{"id": "pin0", "type": "onetimepin"}
	e.f.Idps["pin0"] = pin
	e.f.Policies["p0"] = map[string]any{"id": "p0", "name": "someone else"}
	if err := Up(e.c, e.cfg); err != nil {
		t.Fatal(err)
	}
	e.f.Calls = nil
	e.out.Reset()
	if err := Down(e.c, e.cfg); err != nil {
		t.Fatal(err)
	}
	f := e.f
	if len(f.Tunnels) != 0 || len(f.Records) != 0 || len(f.Apps) != 0 || len(f.Policies) != 1 || len(f.Idps) != 1 {
		t.Errorf("left: %d tunnels, %d records, %d apps, %d policies, %d idps", len(f.Tunnels), len(f.Records), len(f.Apps), len(f.Policies), len(f.Idps))
	}
	var order []string
	for _, c := range f.Calls {
		if strings.HasPrefix(c, "DELETE") {
			order = append(order, strings.Split(c, "/")[len(strings.Split(c, "/"))-2])
		}
	}
	if want := []string{"dns_records", "apps", "policies", "tun1", "cfd_tunnel"}; !slices.Equal(order, want) {
		t.Errorf("delete order %v, want %v (%v)", order, want, f.Calls)
	}
	if _, err := os.Stat(filepath.Join(e.cfg.Dir, "tunnel-token")); err == nil {
		t.Error("tunnel-token remains")
	}
	if _, err := os.Stat(e.cfg.Path); err != nil {
		t.Error("config file removed")
	}
	if !strings.Contains(e.out.String(), "remove or fix these lines") {
		t.Errorf("output:\n%s", e.out)
	}
	// Again: nothing left to delete, no error.
	if err := Down(e.c, e.cfg); err != nil {
		t.Fatal(err)
	}
}

func TestDownKeepsOthers(t *testing.T) {
	e := setup(t)
	e.f.Tunnels["t0"] = map[string]any{"id": "t0", "name": "askpw-test", "status": "down"}
	e.f.Records["r0"] = map[string]any{"id": "r0", "name": "ask.example.com", "type": "CNAME", "content": "other.cfargotunnel.com"}
	e.f.Apps["a0"] = map[string]any{"id": "a0", "name": "mine", "domain": "ask.example.com", "aud": "x"}
	if err := Down(e.c, e.cfg); err != nil {
		t.Fatal(err)
	}
	if len(e.f.Records) != 1 || len(e.f.Apps) != 1 || len(e.f.Tunnels) != 0 {
		t.Errorf("records %v apps %v tunnels %v", e.f.Records, e.f.Apps, e.f.Tunnels)
	}
}

func TestDownStopsWhenTunnelInUseElsewhere(t *testing.T) {
	for _, status := range []string{"healthy", "degraded"} {
		t.Run(status, func(t *testing.T) {
			e := setup(t)
			e.f.Tunnels["t0"] = map[string]any{"id": "t0", "name": "askpw-test", "status": status}
			e.f.Records["r0"] = map[string]any{"id": "r0", "name": "ask.example.com", "type": "CNAME", "content": "t0.cfargotunnel.com"}
			err := Down(e.c, e.cfg)
			if err == nil || !strings.Contains(err.Error(), "--tunnel-name") {
				t.Fatalf("err = %v", err)
			}
			if e.f.Index("DELETE") >= 0 {
				t.Errorf("deleted something: %v", e.f.Calls)
			}
		})
	}
	// With the local tunnel-token, the connected cloudflared is ours: delete it.
	e := setup(t)
	e.f.Tunnels["t0"] = map[string]any{"id": "t0", "name": "askpw-test", "status": "degraded"}
	os.MkdirAll(e.cfg.Dir, 0o700)
	os.WriteFile(filepath.Join(e.cfg.Dir, "tunnel-token"), []byte(cftest.TunnelToken), 0o600)
	if err := Down(e.c, e.cfg); err != nil || len(e.f.Tunnels) != 0 {
		t.Fatalf("err = %v, tunnels %v", err, e.f.Tunnels)
	}
}
