package cloudflare

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/s8a-uk/web-askpass/internal/config"
	"github.com/s8a-uk/web-askpass/internal/msg"
)

const targetSuffix = ".cfargotunnel.com"

// state is what Cloudflare has for the host name and tunnel name.
type state struct {
	host, acc, zone string
	tunnel          *tunnel
	record          *record
}

func (s *state) name() string { return "askpw " + s.host } // name of the Access policy and application

// ours reports whether the DNS record points to our tunnel.
func (s *state) ours() bool {
	return s.record != nil && s.tunnel != nil && s.record.Type == "CNAME" && s.record.Content == s.tunnel.ID+targetSuffix
}

// inUseElsewhere reports whether the tunnel is connected while there is no local tunnel-token:
// another server may use it (one token is for one server only).
func (s *state) inUseElsewhere(tokenPath string) bool {
	_, err := os.Stat(tokenPath)
	return s.tunnel != nil && err != nil && (s.tunnel.Status == "healthy" || s.tunnel.Status == "degraded")
}

func (c *Client) look(cfg config.Config) (*state, error) {
	s := &state{host: strings.TrimPrefix(cfg.PublicURL, "https://")} // Load checked the form
	labels := strings.Split(s.host, ".")
	for i := 0; i < len(labels)-1 && s.zone == ""; i++ {
		var zs []zone
		if _, err := c.do("GET", "/zones?"+url.Values{"name": {strings.Join(labels[i:], ".")}}.Encode(), nil, &zs); err != nil {
			return nil, err
		}
		if len(zs) > 0 {
			s.zone, s.acc = zs[0].ID, zs[0].Account.ID
		}
	}
	if s.zone == "" {
		return nil, errors.New(msg.T("cloudflare.no_zone", s.host))
	}
	if c.account != "" {
		s.acc = c.account
	}
	var ts []tunnel
	if _, err := c.do("GET", "/accounts/"+s.acc+"/cfd_tunnel?"+url.Values{"name": {cfg.Cloudflare.TunnelName}, "is_deleted": {"false"}}.Encode(), nil, &ts); err != nil {
		return nil, err
	}
	if len(ts) > 0 {
		s.tunnel = &ts[0]
	}
	var rs []record
	if _, err := c.do("GET", "/zones/"+s.zone+"/dns_records?"+url.Values{"name": {s.host}}.Encode(), nil, &rs); err != nil {
		return nil, err
	}
	for i := range rs {
		// A CNAME cannot share its name with other records, so if there is one, it is the only one.
		if s.record == nil || rs[i].Type == "CNAME" {
			s.record = &rs[i]
		}
	}
	return s, nil
}

// authDomain returns the Zero Trust team domain, or "" if Zero Trust is not enabled.
func (c *Client) authDomain(acc string) (string, error) {
	var org struct {
		AuthDomain string `json:"auth_domain"`
	}
	_, err := c.do("GET", "/accounts/"+acc+"/access/organizations", nil, &org)
	return org.AuthDomain, err
}

func (c *Client) policy(s *state) (*policy, error) {
	ps, err := list[policy](c, "/accounts/"+s.acc+"/access/policies", url.Values{})
	if err != nil {
		return nil, err
	}
	for i := range ps {
		if ps[i].Name == s.name() {
			return &ps[i], nil
		}
	}
	return nil, nil
}

// app returns the Access application for the host name (any name).
func (c *Client) app(s *state) (*app, error) {
	as, err := list[app](c, "/accounts/"+s.acc+"/access/apps", url.Values{"domain": {s.host}})
	if err != nil {
		return nil, err
	}
	for i := range as {
		if as[i].Domain == s.host {
			return &as[i], nil
		}
	}
	return nil, nil
}

func (c *Client) println(s string) { fmt.Fprintln(c.out, s) }

// Up creates or updates the tunnel, Access and DNS, writes tunnel-token and the config file.
// Running it again gives the same result.
func Up(c *Client, cfg config.Config) error {
	if len(cfg.Access.Emails) == 0 {
		return errors.New(msg.T("cloudflare.need_email"))
	}
	s, err := c.look(cfg)
	if err != nil {
		return err
	}
	if s.record != nil && !s.ours() {
		return errors.New(msg.T("cloudflare.dns_conflict", s.host, s.record.Type+" "+s.record.Content))
	}
	tokenPath := filepath.Join(cfg.Dir, "tunnel-token")
	if s.inUseElsewhere(tokenPath) {
		return errors.New(msg.T("cloudflare.tunnel_in_use", cfg.Cloudflare.TunnelName))
	}
	team, err := c.authDomain(s.acc)
	switch {
	case noOrganization(err):
		return fmt.Errorf("%s (%w)", msg.T("cloudflare.no_zero_trust"), err)
	case err != nil: // a token without permission, a rate limit or a network error: not a missing Zero Trust
		return err
	case team == "":
		return errors.New(msg.T("cloudflare.no_zero_trust"))
	}
	a, err := c.app(s)
	if err != nil {
		return err
	}
	if a != nil && a.Name != s.name() {
		return errors.New(msg.T("cloudflare.app_conflict", s.host, a.Name))
	}

	if s.tunnel == nil {
		s.tunnel = &tunnel{}
		if _, err := c.do("POST", "/accounts/"+s.acc+"/cfd_tunnel", map[string]any{"name": cfg.Cloudflare.TunnelName, "config_src": "cloudflare"}, s.tunnel); err != nil {
			return err
		}
		c.println(msg.T("cloudflare.created", msg.T("cloudflare.what.tunnel", cfg.Cloudflare.TunnelName, s.tunnel.ID)))
	} else {
		c.println(msg.T("cloudflare.exists", msg.T("cloudflare.what.tunnel", cfg.Cloudflare.TunnelName, s.tunnel.ID)))
	}
	service := fmt.Sprintf("http://127.0.0.1:%d", cfg.Port)
	ingress := map[string]any{"config": map[string]any{"ingress": []map[string]any{{"hostname": s.host, "service": service}, {"service": "http_status:404"}}}}
	if _, err := c.do("PUT", "/accounts/"+s.acc+"/cfd_tunnel/"+s.tunnel.ID+"/configurations", ingress, nil); err != nil {
		return err
	}
	c.println(msg.T("cloudflare.updated", msg.T("cloudflare.what.ingress", s.host, service)))

	// Access before DNS: the host name must not resolve before Access protects it.
	idps, err := list[idp](c, "/accounts/"+s.acc+"/access/identity_providers", url.Values{})
	if err != nil {
		return err
	}
	var pin *idp
	for i := range idps {
		if idps[i].Type == "onetimepin" {
			pin = &idps[i]
		}
	}
	if pin == nil {
		pin = &idp{}
		if _, err := c.do("POST", "/accounts/"+s.acc+"/access/identity_providers", map[string]any{"name": "One-time PIN", "type": "onetimepin", "config": map[string]any{}}, pin); err != nil {
			return err
		}
		c.println(msg.T("cloudflare.created", msg.T("cloudflare.what.idp")))
	}

	p, err := c.policy(s)
	if err != nil {
		return err
	}
	// exclude and require are given empty, so a PUT also removes those added by hand.
	pbody := map[string]any{"name": s.name(), "decision": "allow", "include": rules(cfg.Access.Emails), "exclude": []any{}, "require": []any{}}
	switch {
	case p == nil:
		p = &policy{}
		if _, err := c.do("POST", "/accounts/"+s.acc+"/access/policies", pbody, p); err != nil {
			return err
		}
		c.println(msg.T("cloudflare.created", msg.T("cloudflare.what.policy", s.name())))
	default:
		// Re-apply every time, as for the application: a rule added by hand (everyone, bypass) is removed.
		if _, err := c.do("PUT", "/accounts/"+s.acc+"/access/policies/"+p.ID, pbody, nil); err != nil {
			return err
		}
		c.println(msg.T("cloudflare.updated", msg.T("cloudflare.what.policy", s.name())))
	}

	abody := map[string]any{
		"name": s.name(), "type": "self_hosted", "domain": s.host, "session_duration": "24h",
		"allowed_idps": []string{pin.ID}, "auto_redirect_to_identity": true,
		"policies": []map[string]any{{"id": p.ID, "precedence": 1}},
	}
	if a == nil {
		a = &app{}
		if _, err := c.do("POST", "/accounts/"+s.acc+"/access/apps", abody, a); err != nil {
			return err
		}
		c.println(msg.T("cloudflare.created", msg.T("cloudflare.what.app", s.name())))
	} else {
		// Re-apply every time so a hand-edited or re-linked application is repaired.
		if _, err := c.do("PUT", "/accounts/"+s.acc+"/access/apps/"+a.ID, abody, nil); err != nil {
			return err
		}
		c.println(msg.T("cloudflare.updated", msg.T("cloudflare.what.app", s.name())))
	}

	target := s.tunnel.ID + targetSuffix
	if s.record == nil {
		if _, err := c.do("POST", "/zones/"+s.zone+"/dns_records", map[string]any{"type": "CNAME", "name": s.host, "content": target, "proxied": true, "comment": "askpw"}, nil); err != nil {
			return err
		}
		c.println(msg.T("cloudflare.created", msg.T("cloudflare.what.dns", s.host, target)))
	} else {
		c.println(msg.T("cloudflare.exists", msg.T("cloudflare.what.dns", s.host, target)))
	}

	var token string
	if _, err := c.do("GET", "/accounts/"+s.acc+"/cfd_tunnel/"+s.tunnel.ID+"/token", nil, &token); err != nil {
		return err
	}
	if err := writeToken(tokenPath, token); err != nil {
		return err
	}
	c.println(msg.T("cloudflare.token_written", tokenPath))

	want := cfg
	want.Access.TeamDomain, want.Access.Aud = team, a.Aud
	return c.writeConfig(want)
}

// writeToken writes the tunnel token (mode 600) through a temporary file. The token is never printed.
func writeToken(path, token string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tunnel-token-*") // mode 600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(token)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// writeConfig creates the config file, or prints the lines to add or fix if it exists.
func (c *Client) writeConfig(want config.Config) error {
	err := config.WriteNew(want.Path, want)
	if err == nil {
		c.println(msg.T("cloudflare.config_written", want.Path))
		return nil
	}
	if !errors.Is(err, fs.ErrExist) {
		return err
	}
	lines := config.DiffLines(want)
	if lines == "" {
		c.println(msg.T("cloudflare.config_ok", want.Path))
		return nil
	}
	c.println(msg.T("cloudflare.config_add", want.Path))
	fmt.Fprint(c.out, "\n"+lines+"\n")
	return nil
}

func statErr(path string) error { _, err := os.Stat(path); return err }

// Status prints the tunnel, DNS, Access, tunnel-token and whether the config file matches Cloudflare.
// The comparison uses the config file itself, not values given by options or environment variables.
func Status(c *Client, cfg config.Config) error {
	file, fileErr := config.FromFile(cfg.Path)
	s, err := c.look(cfg)
	if err != nil {
		return err
	}
	none := msg.T("cloudflare.none")
	match := true
	if s.tunnel != nil {
		c.println(msg.T("cloudflare.status_tunnel", s.tunnel.ID, s.tunnel.Status))
	} else {
		c.println(msg.T("cloudflare.status_tunnel", none, cfg.Cloudflare.TunnelName))
		match = false
	}
	if s.record != nil {
		c.println(msg.T("cloudflare.status_dns", s.record.Type+" "+s.record.Content))
	} else {
		c.println(msg.T("cloudflare.status_dns", none))
	}
	match = match && s.ours()

	team, err := c.authDomain(s.acc)
	if err != nil && !noOrganization(err) {
		return err
	}
	if err != nil || team == "" {
		c.println(msg.T("cloudflare.status_access", none, "-"))
		match = false
	} else {
		a, err := c.app(s)
		if err != nil {
			return err
		}
		p, err := c.policy(s)
		if err != nil {
			return err
		}
		var emails []string
		if p != nil {
			emails = p.emails()
		}
		if p != nil && !p.only(emails) {
			c.println(msg.T("cloudflare.policy_extra", s.name()))
			match = false
		}
		if a != nil && !a.only(s.name(), p) {
			c.println(msg.T("cloudflare.app_extra", s.host))
			match = false
		}
		if a != nil {
			c.println(msg.T("cloudflare.status_access", a.Name+" "+a.Aud, strings.Join(emails, ", ")))
		} else {
			c.println(msg.T("cloudflare.status_access", none, strings.Join(emails, ", ")))
		}
		match = match && fileErr == nil && a != nil && p != nil && a.Aud == file.Access.Aud && strings.EqualFold(team, file.Access.TeamDomain) &&
			config.SameEmails(emails, file.Access.Emails) && file.Publish == "cloudflared" &&
			strings.EqualFold(strings.TrimSuffix(file.PublicURL, "/"), "https://"+s.host) && file.Cloudflare.TunnelName == cfg.Cloudflare.TunnelName
	}

	tokenPath := filepath.Join(cfg.Dir, "tunnel-token")
	if _, err := os.Stat(tokenPath); err == nil {
		c.println(msg.T("cloudflare.status_token", tokenPath))
	} else {
		c.println(msg.T("cloudflare.status_token", none))
		match = false
	}
	switch {
	case errors.Is(statErr(cfg.Path), fs.ErrNotExist):
		c.println(msg.T("cloudflare.status_config", cfg.Path, none))
	case match:
		c.println(msg.T("cloudflare.status_config", cfg.Path, msg.T("cloudflare.config_match")))
	default:
		c.println(msg.T("cloudflare.status_config", cfg.Path, msg.T("cloudflare.config_mismatch")))
	}
	return nil
}

// Down deletes, in reverse order, only what "up" made, then tunnel-token. It keeps the config file
// and the One-time PIN login method (other applications may use it).
func Down(c *Client, cfg config.Config) error {
	s, err := c.look(cfg)
	if err != nil {
		return err
	}
	tokenPath := filepath.Join(cfg.Dir, "tunnel-token")
	if s.inUseElsewhere(tokenPath) { // stop before changing anything
		return errors.New(msg.T("cloudflare.down_tunnel_in_use", cfg.Cloudflare.TunnelName))
	}
	if s.record != nil {
		if s.ours() {
			if _, err := c.do("DELETE", "/zones/"+s.zone+"/dns_records/"+s.record.ID, nil, nil); err != nil {
				return err
			}
			c.println(msg.T("cloudflare.deleted", msg.T("cloudflare.what.dns", s.host, s.record.Content)))
		} else {
			c.println(msg.T("cloudflare.dns_keep", s.host, s.record.Type+" "+s.record.Content))
		}
	}
	team, err := c.authDomain(s.acc)
	if err != nil && !noOrganization(err) {
		return err // Access may exist: do not report success with it left behind
	}
	if err != nil {
		c.println(err.Error()) // no Zero Trust organization: nothing of Access to delete
	}
	if err == nil && team != "" {
		a, err := c.app(s)
		if err != nil {
			return err
		}
		if a != nil && a.Name == s.name() {
			if _, err := c.do("DELETE", "/accounts/"+s.acc+"/access/apps/"+a.ID, nil, nil); err != nil {
				return err
			}
			c.println(msg.T("cloudflare.deleted", msg.T("cloudflare.what.app", s.name())))
		}
		p, err := c.policy(s)
		if err != nil {
			return err
		}
		if p != nil {
			if _, err := c.do("DELETE", "/accounts/"+s.acc+"/access/policies/"+p.ID, nil, nil); err != nil {
				return err
			}
			c.println(msg.T("cloudflare.deleted", msg.T("cloudflare.what.policy", s.name())))
		}
	}
	if s.tunnel != nil {
		if _, err := c.do("DELETE", "/accounts/"+s.acc+"/cfd_tunnel/"+s.tunnel.ID+"/connections", nil, nil); err != nil {
			return err
		}
		if _, err := c.do("DELETE", "/accounts/"+s.acc+"/cfd_tunnel/"+s.tunnel.ID, nil, nil); err != nil {
			return err
		}
		c.println(msg.T("cloudflare.deleted", msg.T("cloudflare.what.tunnel", cfg.Cloudflare.TunnelName, s.tunnel.ID)))
	} else {
		c.println(msg.T("cloudflare.not_found", msg.T("cloudflare.what.tunnel", cfg.Cloudflare.TunnelName, "-")))
	}
	if err := os.Remove(tokenPath); err == nil {
		c.println(msg.T("cloudflare.deleted", tokenPath))
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if _, err := os.Stat(cfg.Path); err == nil {
		c.println(msg.T("cloudflare.config_remove", cfg.Path))
	}
	return nil
}
