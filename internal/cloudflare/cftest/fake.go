// Package cftest is an in-memory Cloudflare API for the tests of "askpw cloudflare" (unit and e2e).
package cftest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
)

const (
	APIToken    = "api-secret-123"
	TunnelToken = "tunnel-secret-456"
)

// API is an in-memory Cloudflare API, for tests for one zone (example.com, account acc1).
type API struct {
	mu       sync.Mutex
	n        int
	Calls    []string // "METHOD /path" without the query
	Org      bool
	Tunnels  map[string]map[string]any
	Records  map[string]map[string]any
	Idps     map[string]map[string]any
	Policies map[string]map[string]any
	Apps     map[string]map[string]any
}

func New() *API {
	return &API{Org: true, Tunnels: map[string]map[string]any{}, Records: map[string]map[string]any{},
		Idps: map[string]map[string]any{}, Policies: map[string]map[string]any{}, Apps: map[string]map[string]any{}}
}

func (f *API) id(prefix string) string { f.n++; return fmt.Sprintf("%s%d", prefix, f.n) }

func values(m map[string]map[string]any, keep func(map[string]any) bool) []map[string]any {
	out := []map[string]any{}
	for _, v := range m {
		if keep == nil || keep(v) {
			out = append(out, v)
		}
	}
	return out
}

func (f *API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+APIToken {
		w.WriteHeader(403)
		json.NewEncoder(w).Encode(map[string]any{"success": false, "errors": []map[string]any{{"code": 10000, "message": "Authentication error"}}})
		return
	}
	var body map[string]any
	if b, _ := io.ReadAll(r.Body); len(b) > 0 {
		json.Unmarshal(b, &body)
	}
	p, q := r.URL.Path, r.URL.Query()
	f.Calls = append(f.Calls, r.Method+" "+p)
	seg := strings.Split(strings.Trim(p, "/"), "/")
	ok := func(result any) {
		json.NewEncoder(w).Encode(map[string]any{"success": true, "errors": []any{}, "result": result})
	}
	fail := func(status, code int, m string) {
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(map[string]any{"success": false, "errors": []map[string]any{{"code": code, "message": m}}, "result": nil})
	}
	// collection handles list, create, update and delete on m under the path /.../<name>[/<id>].
	collection := func(m map[string]map[string]any, prefix string, keep func(map[string]any) bool) {
		switch {
		case r.Method == "GET":
			all := values(m, keep)
			slices.SortFunc(all, func(a, b map[string]any) int { return strings.Compare(a["id"].(string), b["id"].(string)) })
			page, _ := strconv.Atoi(q.Get("page"))
			if page < 1 { // not a paged list
				ok(all)
				return
			}
			// Pages of 2, so the tests go past the first page.
			json.NewEncoder(w).Encode(map[string]any{"success": true, "errors": []any{},
				"result": all[min(len(all), (page-1)*2):min(len(all), page*2)], "result_info": map[string]any{"total_pages": max(1, (len(all)+1)/2)}})
		case r.Method == "POST":
			body["id"] = f.id(prefix)
			if prefix == "app" {
				body["aud"] = "aud-" + body["id"].(string)
			}
			m[body["id"].(string)] = body
			ok(body)
		case r.Method == "PUT" && m[seg[len(seg)-1]] != nil:
			id := seg[len(seg)-1]
			body["id"] = id
			if prefix == "app" {
				body["aud"] = m[id]["aud"]
			}
			m[id] = body
			ok(body)
		case r.Method == "DELETE" && m[seg[len(seg)-1]] != nil:
			delete(m, seg[len(seg)-1])
			ok(map[string]any{"id": seg[len(seg)-1]})
		default:
			fail(404, 7003, "not found")
		}
	}
	switch {
	case p == "/zones":
		if q.Get("name") == "example.com" {
			ok([]any{map[string]any{"id": "zone1", "account": map[string]any{"id": "acc1"}}})
		} else {
			ok([]any{})
		}
	case strings.HasPrefix(p, "/zones/zone1/dns_records"):
		collection(f.Records, "rec", func(v map[string]any) bool { return v["name"] == q.Get("name") })
	case p == "/accounts/acc1/access/organizations":
		if f.Org {
			ok(map[string]any{"auth_domain": "team.cloudflareaccess.com"})
		} else {
			fail(404, 12130, "access.api.error.not_found")
		}
	case strings.HasPrefix(p, "/accounts/acc1/access/identity_providers"):
		collection(f.Idps, "idp", nil)
	case strings.HasPrefix(p, "/accounts/acc1/access/policies"):
		collection(f.Policies, "pol", nil)
	case strings.HasPrefix(p, "/accounts/acc1/access/apps"):
		collection(f.Apps, "app", nil)
	case strings.HasSuffix(p, "/configurations") && r.Method == "PUT" && f.Tunnels[seg[3]] != nil:
		f.Tunnels[seg[3]]["config"] = body["config"]
		ok(body)
	case strings.HasSuffix(p, "/token") && f.Tunnels[seg[3]] != nil:
		ok(TunnelToken)
	case strings.HasSuffix(p, "/connections") && r.Method == "DELETE" && f.Tunnels[seg[3]] != nil:
		f.Tunnels[seg[3]]["status"] = "down"
		ok(nil)
	case strings.HasPrefix(p, "/accounts/acc1/cfd_tunnel"):
		if r.Method == "POST" {
			body["status"] = "inactive"
		}
		if r.Method == "DELETE" && len(seg) == 4 && f.Tunnels[seg[3]] != nil && f.Tunnels[seg[3]]["status"] == "healthy" {
			fail(400, 1022, "tunnel has active connections")
			return
		}
		collection(f.Tunnels, "tun", func(v map[string]any) bool { return v["name"] == q.Get("name") })
	default:
		fail(404, 7000, "no route")
	}
}

// Index returns the position of the first call that starts with "METHOD /path", or -1.
func (f *API) Index(call string) int {
	return slices.IndexFunc(f.Calls, func(c string) bool { return strings.HasPrefix(c, call) })
}
