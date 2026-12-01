package api_test

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Andste82/chaos-gateway/internal/auth"
)

func TestLoginSessionCSRFAndLogout(t *testing.T) {
	g := newGW(t)
	g.finishSetup()
	g.token = "" // from here: the browser's way, with a cookie
	if r := g.do("GET", "/state", nil, nil, nil); r.Status != 401 || r.code(t) != "unauthorized" || r.Header.Get("WWW-Authenticate") == "" {
		t.Fatalf("no credentials: %d %s", r.Status, r.Body)
	}
	if r := g.do("POST", "/auth/login", map[string]any{"password": "wrong password!!"}, nil, nil); r.Status != 401 {
		t.Errorf("a wrong password: %d", r.Status)
	}
	r := g.do("POST", "/auth/login", map[string]any{"password": adminPassword}, nil, nil)
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	sess := r.json(t)
	csrf, _ := sess["csrf_token"].(string)
	if sess["kind"] != "session" || sess["scope"] != "full" || csrf == "" {
		t.Fatalf("%v", sess)
	}
	// M5-18: over plain HTTP (this test server) the cookie keeps its plain name, not Secure;
	// the __Host- prefixed name is used only over TLS (api.HostSessionCookie, unit-tested).
	cookie := r.Header.Get("Set-Cookie")
	if !strings.Contains(cookie, "chaosgw_session=") || strings.Contains(cookie, "__Host-") ||
		strings.Contains(cookie, "Secure") || !strings.Contains(cookie, "HttpOnly") || !strings.Contains(cookie, "SameSite=Strict") {
		t.Errorf("cookie %q", cookie)
	}
	// reads work with the cookie alone, unsafe methods need the CSRF token
	if r := g.do("GET", "/state", nil, nil, nil); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	if r := g.do("GET", "/auth/session", nil, nil, nil); r.json(t)["csrf_token"] != csrf {
		t.Errorf("%s", r.Body)
	}
	body := map[string]any{"name": "ci", "scope": "read"}
	if r := g.do("POST", "/auth/tokens", body, nil, nil); r.Status != 403 || r.code(t) != "csrf_failed" {
		t.Errorf("no CSRF token: %d %s", r.Status, r.Body)
	}
	if r := g.do("POST", "/auth/tokens", body, map[string]string{"X-CSRF-Token": "wrong"}, nil); r.Status != 403 || r.code(t) != "csrf_failed" {
		t.Errorf("a wrong CSRF token: %d %s", r.Status, r.Body)
	}
	if r := g.do("POST", "/auth/tokens", body, map[string]string{"X-CSRF-Token": csrf}, nil); r.Status != 201 {
		t.Errorf("with the CSRF token: %d %s", r.Status, r.Body)
	}
	// the actions of a session are the admin user's, not an API token's
	e, _, _ := g.log.List(auditFilter(), "", 1)
	if len(e) == 0 || e[0].Via != "ui" || e[0].Actor.ID != "admin" {
		t.Errorf("%+v", e)
	}
	if r := g.do("POST", "/auth/logout", nil, map[string]string{"X-CSRF-Token": csrf}, nil); r.Status != 204 {
		t.Errorf("logout: %d", r.Status)
	}
	if r := g.do("GET", "/state", nil, nil, nil); r.Status != 401 {
		t.Errorf("the session is still valid after the logout: %d", r.Status)
	}
}

func TestTheLoginIsRateLimited(t *testing.T) {
	g := newGW(t)
	g.finishSetup()
	g.token = ""
	var fifth, last resp
	for i := 0; i < 6; i++ {
		last = g.do("POST", "/auth/login", map[string]any{"password": "wrong password!!"}, nil, nil)
		if i == 4 {
			fifth = last
		}
	}
	if last.Status != 429 || last.code(t) != "rate_limited" {
		t.Fatalf("%d %s %v", last.Status, last.Body, last.Header)
	}
	// Retry-After is the wait in whole seconds, rounded up: the fifth failure starts a wait of exactly 5 seconds and answers 6, the
	// attempt after it (a few milliseconds later) the time that is left
	if fifth.Status != 429 || fifth.Header.Get("Retry-After") != "6" {
		t.Errorf("the fifth failure: %d, Retry-After %q, want 429 and 6", fifth.Status, fifth.Header.Get("Retry-After"))
	}
	if ra := last.Header.Get("Retry-After"); ra != "5" && ra != "6" {
		t.Errorf("Retry-After %q after the fifth failure, want 5 or 6", ra)
	}
	// even the right password has to wait
	if r := g.do("POST", "/auth/login", map[string]any{"password": adminPassword}, nil, nil); r.Status != 429 {
		t.Errorf("%d", r.Status)
	}
}

// M5-20 test: the login rate limiter keys on the real peer address, not a client-supplied header
// (server.go SetTrustedProxies(nil)): a rotating X-Forwarded-For does not reset the count.
func TestXForwardedForDoesNotChooseTheClient(t *testing.T) {
	g := newGW(t)
	g.finishSetup()
	g.token = ""
	var last resp
	for i := 0; i < 6; i++ {
		xff := fmt.Sprintf("10.%d.%d.%d", i, i, i)
		last = g.do("POST", "/auth/login", map[string]any{"password": "wrong password!!"}, map[string]string{"X-Forwarded-For": xff}, nil)
	}
	if last.Status != 429 || last.code(t) != "rate_limited" {
		t.Fatalf("a rotating X-Forwarded-For avoided the rate limit: %d %s", last.Status, last.Body)
	}
}

// M5-20 test: no CORS headers are ever sent, and a cross-origin session request still needs CSRF.
func TestNoCORSHeaders(t *testing.T) {
	g := newGW(t)
	g.finishSetup()
	g.token = "" // from here: the browser's way, with a session cookie
	if r := g.do("POST", "/auth/login", map[string]any{"password": adminPassword}, nil, nil); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	r := g.do("GET", "/state", nil, map[string]string{"Origin": "https://evil.example"}, nil)
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	for h := range r.Header {
		if strings.HasPrefix(h, "Access-Control-") {
			t.Errorf("a CORS header was sent: %s: %s", h, r.Header.Get(h))
		}
	}
	// a session request from "evil.example", without the real CSRF token, is still refused
	if r := g.do("POST", "/auth/tokens", map[string]any{"name": "cross-origin", "scope": "read"},
		map[string]string{"Origin": "https://evil.example"}, nil); r.Status != 403 || r.code(t) != "csrf_failed" {
		t.Errorf("%d %s", r.Status, r.Body)
	}
}

func TestTokenScopesAndTheirLifecycle(t *testing.T) {
	g := ready(t)
	// create tokens of each scope; the value appears once
	mk := func(scope string) (id, value string) {
		r := g.do("POST", "/auth/tokens", map[string]any{"name": scope + "-token", "scope": scope}, nil, nil)
		if r.Status != 201 {
			t.Fatalf("%d %s", r.Status, r.Body)
		}
		j := r.json(t)
		return j["id"].(string), j["token"].(string)
	}
	readID, readTok := mk("read")
	_, ovTok := mk("overlays")
	_, fullTok := mk("full")
	if !strings.HasPrefix(readTok, "cgw_") {
		t.Errorf("token %q", readTok)
	}
	list := g.do("GET", "/auth/tokens", nil, nil, nil)
	if strings.Contains(string(list.Body), readTok) || strings.Contains(string(list.Body), `"token"`) {
		t.Fatalf("the list shows a token value: %s", list.Body)
	}

	cfgBody := map[string]any{"management": map[string]any{"ui_port": 9443}}
	as := func(tok string, f func() resp) resp { g.token = tok; return f() }
	patch := func() resp {
		return g.do("POST", "/revisions", cfgBody, map[string]string{"Content-Type": "application/merge-patch+json", "If-Match": `"1"`}, nil)
	}
	// read: GET yes, writes no
	if r := as(readTok, func() resp { return g.do("GET", "/networks", nil, nil, nil) }); r.Status != 200 {
		t.Errorf("read GET: %d", r.Status)
	}
	if r := as(readTok, patch); r.Status != 403 || r.code(t) != "forbidden" {
		t.Errorf("read POST /revisions: %d %s", r.Status, r.Body)
	}
	if r := as(ovTok, patch); r.Status != 403 {
		t.Errorf("overlays POST /revisions: %d", r.Status)
	}
	if r := as(readTok, func() resp { return g.do("GET", "/auth/tokens", nil, nil, nil) }); r.Status != 403 {
		t.Errorf("read GET /auth/tokens: %d", r.Status)
	}
	// secret downloads need full
	if r := as(readTok, func() resp { return g.do("GET", "/networks/lab-hub/clients/rA/export", nil, nil, nil) }); r.Status != 403 {
		t.Errorf("read export: %d", r.Status)
	}
	if r := as(fullTok, patch); r.Status != 201 {
		t.Errorf("full POST /revisions: %d %s", r.Status, r.Body)
	}
	// a wrong token is not anonymous
	if r := as("cgw_wrong", func() resp { return g.do("GET", "/state", nil, nil, nil) }); r.Status != 401 {
		t.Errorf("wrong token: %d", r.Status)
	}
	if r := as("", func() resp { return g.do("GET", "/state", nil, map[string]string{"Authorization": "Basic abc"}, nil) }); r.Status != 401 {
		t.Errorf("a wrong scheme: %d", r.Status)
	}
	// revoked
	g.token = fullTok
	if r := g.do("DELETE", "/auth/tokens/"+readID, nil, nil, nil); r.Status != 204 {
		t.Fatalf("%d", r.Status)
	}
	if r := g.do("DELETE", "/auth/tokens/"+readID, nil, nil, nil); r.Status != 404 {
		t.Errorf("deleting twice: %d", r.Status)
	}
	if r := as(readTok, func() resp { return g.do("GET", "/state", nil, nil, nil) }); r.Status != 401 {
		t.Errorf("a revoked token works: %d", r.Status)
	}
	// who am I
	g.token = ovTok
	if s := g.do("GET", "/auth/session", nil, nil, nil).json(t); s["kind"] != "token" || s["scope"] != "overlays" || s["token"] == nil {
		t.Errorf("%v", s)
	}
}

func TestTokenValidation(t *testing.T) {
	g := ready(t)
	g.badRequest = true // every body in this loop is deliberately invalid
	for name, body := range map[string]any{
		"no name":       map[string]any{"scope": "read"},
		"bad scope":     map[string]any{"name": "x", "scope": "root"},
		"service scope": map[string]any{"name": "x", "scope": "service"},
		"long name":     map[string]any{"name": strings.Repeat("x", 65), "scope": "read"},
		"bad duration":  map[string]any{"name": "x", "scope": "read", "expires_in": "soon"},
		"unknown field": map[string]any{"name": "x", "scope": "read", "admin": true},
	} {
		if r := g.do("POST", "/auth/tokens", body, nil, nil); r.Status != 422 || r.code(t) != "validation_failed" {
			t.Errorf("%s: %d %s", name, r.Status, r.Body)
		}
	}
	if r := g.do("POST", "/auth/tokens", "{not json", nil, nil); r.Status != 400 || r.code(t) != "bad_request" {
		t.Errorf("malformed: %d %s", r.Status, r.Body)
	}
	g.badRequest = false
	// an expiring token
	r := g.do("POST", "/auth/tokens", map[string]any{"name": "short", "scope": "read", "expires_in": "1h"}, nil, nil)
	if r.Status != 201 || r.json(t)["expires_at"] == nil {
		t.Errorf("%d %s", r.Status, r.Body)
	}
}

// #169: the spec's maxLength: 64 for a token name counts characters (code points), as JSON Schema
// and the web UI do, so 64 umlauts (128 bytes) are a valid name and 65 are not. Before the fix the
// gateway counted bytes and refused a name that the spec and the UI accept.
func TestATokenNameIsLimitedTo64CharactersNotBytes(t *testing.T) {
	g := ready(t)
	name := strings.Repeat("ä", 64)
	r := g.do("POST", "/auth/tokens", map[string]any{"name": name, "scope": "read"}, nil, nil)
	if r.Status != 201 || r.json(t)["name"] != name {
		t.Fatalf("64 characters (128 bytes): %d %s", r.Status, r.Body)
	}
	g.badRequest = true // 65 characters break the spec's maxLength on purpose
	r = g.do("POST", "/auth/tokens", map[string]any{"name": name + "ä", "scope": "read"}, nil, nil)
	g.badRequest = false
	if r.Status != 422 || r.code(t) != "validation_failed" {
		t.Fatalf("65 characters: %d %s", r.Status, r.Body)
	}
	errs, _ := r.json(t)["errors"].([]any)
	if len(errs) != 1 {
		t.Fatalf("want one problem, got %s", r.Body)
	}
	if e, _ := errs[0].(map[string]any); e["path"] != "/name" || e["code"] != "max_length" {
		t.Errorf("want /name max_length, got %s", r.Body)
	}
}

// M5-10 test: a body past the per-operation size limit is 413, not 400.
func TestAnOversizedBodyIs413(t *testing.T) {
	g := ready(t)
	g.badRequest = true // the oversized body itself is deliberately invalid
	oversized := append([]byte(`{"name":"`), bytes.Repeat([]byte("x"), 1<<20)...)
	oversized = append(oversized, []byte(`","scope":"read"}`)...)
	if r := g.do("POST", "/auth/tokens", oversized, nil, nil); r.Status != 413 || r.code(t) != "payload_too_large" {
		t.Errorf("%d %s", r.Status, r.Body)
	}
}

func TestChangingThePassword(t *testing.T) {
	g := newGW(t)
	g.finishSetup()
	g.token = ""
	login := func(pw string) resp {
		return g.do("POST", "/auth/login", map[string]any{"password": pw}, nil, nil)
	}
	r := login(adminPassword)
	csrf := r.json(t)["csrf_token"].(string)
	h := map[string]string{"X-CSRF-Token": csrf}
	if r := g.do("POST", "/auth/password", map[string]any{"current": "wrong password!!", "new": "another long password"}, h, nil); r.Status != 422 {
		t.Errorf("wrong current: %d %s", r.Status, r.Body)
	}
	g.badRequest = true // "short" is shorter than the schema's minLength
	if r := g.do("POST", "/auth/password", map[string]any{"current": adminPassword, "new": "short"}, h, nil); r.Status != 422 {
		t.Errorf("too short: %d", r.Status)
	}
	g.badRequest = false
	if r := g.do("POST", "/auth/password", map[string]any{"current": adminPassword, "new": "another long password"}, h, nil); r.Status != 204 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	// the session of the caller goes on; the old password is gone
	if r := g.do("GET", "/state", nil, nil, nil); r.Status != 200 {
		t.Errorf("the own session ended: %d", r.Status)
	}
	g2 := &http.Client{}
	_ = g2
	g.client.Jar = nil
	if r := login(adminPassword); r.Status != 401 {
		t.Errorf("the old password works: %d", r.Status)
	}
	if r := login("another long password"); r.Status != 200 {
		t.Errorf("the new password: %d", r.Status)
	}
}

func TestAResetFromTheCommandLineEndsSessions(t *testing.T) {
	// the GET below right after the reset must not fall inside auth.refresh's rate-limit window
	// (M5-09), or it would read the file-change too late and this test would be a real-time race.
	saved := auth.RefreshInterval
	auth.RefreshInterval = 0
	t.Cleanup(func() { auth.RefreshInterval = saved })

	g := newGW(t)
	g.finishSetup()
	g.token = ""
	if r := g.do("POST", "/auth/login", map[string]any{"password": adminPassword}, nil, nil); r.Status != 200 {
		t.Fatal(r.Status)
	}
	if r := g.do("GET", "/state", nil, nil, nil); r.Status != 200 {
		t.Fatal(r.Status)
	}
	resetPasswordFromOutside(t, g, "reset by the operator!")
	if r := g.do("GET", "/state", nil, nil, nil); r.Status != 401 {
		t.Errorf("the session survived the reset: %d", r.Status)
	}
	g.client.Jar = nil
	if r := g.do("POST", "/auth/login", map[string]any{"password": "reset by the operator!"}, nil, nil); r.Status != 200 {
		t.Errorf("the reset password: %d", r.Status)
	}
}
