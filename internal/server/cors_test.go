// CORS allow-list tests (release hardening, task 3): the wildcard
// "Access-Control-Allow-Origin: *" is GONE. Only the exact Wails desktop
// window origins are reflected; same-origin browsers need nothing; arbitrary
// websites get no header (browser blocks the read). Vary: Origin is set on
// every response because the outcome depends on the request Origin.
package server

import (
	"net/http"
	"strings"
	"testing"
)

// TestCORSAllowListEndpoints runs the allow-list against the REAL production
// chain (newBareServer → wrapped handler → full mux): SSE-adjacent GETs, the
// settings-save endpoint, the test-connection endpoint, and error responses.
func TestCORSAllowListEndpoints(t *testing.T) {
	_, addr := newBareServer(t, Options{})
	base := "http://" + addr

	cases := []struct {
		name            string
		method, path    string
		body            string // "" = no body
		origin          string // "" = do not send the header
		wantAllowOrigin string // "" = expect NO Access-Control-Allow-Origin
	}{
		// Allowed: the three Wails desktop window origin variants.
		{"health wails http", http.MethodGet, "/api/v1/health", "", "http://wails.localhost", "http://wails.localhost"},
		{"health wails https", http.MethodGet, "/api/v1/health", "", "https://wails.localhost", "https://wails.localhost"},
		{"health wails scheme", http.MethodGet, "/api/v1/health", "", "wails://wails.localhost", "wails://wails.localhost"},
		// Settings-save endpoint (PUT, JSON body, loopback client → writable).
		{"settings save allowed", http.MethodPut, "/api/v1/settings", `{}`, "http://wails.localhost", "http://wails.localhost"},
		// Test-connection endpoint.
		{"engine test allowed", http.MethodPost, "/api/v1/engine/test", `{}`, "http://wails.localhost", "http://wails.localhost"},
		{"network settings allowed", http.MethodGet, "/api/v1/settings/network", "", "http://wails.localhost", "http://wails.localhost"},
		// Error responses carry the same treatment (headers set before mux).
		{"error 404 allowed", http.MethodGet, "/api/v1/definitely-not-a-route", "", "http://wails.localhost", "http://wails.localhost"},
		// No Origin (same-origin browser GET): no header needed.
		{"health no origin", http.MethodGet, "/api/v1/health", "", "", ""},
		{"settings save no origin", http.MethodPut, "/api/v1/settings", `{}`, "", ""},
		// Arbitrary / lookalike origins: NO header (exact string match only).
		{"health evil origin", http.MethodGet, "/api/v1/health", "", "http://evil.example", ""},
		{"health suffix trick", http.MethodGet, "/api/v1/health", "", "http://wails.localhost.evil.example", ""},
		{"health prefix trick", http.MethodGet, "/api/v1/health", "", "http://evilwails.localhost", ""},
		{"health phone LAN origin", http.MethodGet, "/api/v1/health", "", "http://192.168.102.5:9191", ""},
		{"settings save evil", http.MethodPut, "/api/v1/settings", `{}`, "http://evil.example", ""},
		{"error 404 evil", http.MethodGet, "/api/v1/definitely-not-a-route", "", "http://evil.example", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var body *strings.Reader
			if c.body == "" {
				body = strings.NewReader("")
			} else {
				body = strings.NewReader(c.body)
			}
			req, err := http.NewRequest(c.method, base+c.path, body)
			if err != nil {
				t.Fatalf("request: %v", err)
			}
			if c.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			if c.origin != "" {
				req.Header.Set("Origin", c.origin)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("do %s %s: %v", c.method, c.path, err)
			}
			defer resp.Body.Close()
			if c.method == http.MethodGet && c.path == "/api/v1/health" && resp.StatusCode != http.StatusOK {
				t.Fatalf("health status = %d, want 200", resp.StatusCode)
			}
			if got := resp.Header.Get("Access-Control-Allow-Origin"); got != c.wantAllowOrigin {
				t.Errorf("Access-Control-Allow-Origin = %q, want %q", got, c.wantAllowOrigin)
			}
			// Vary: Origin on EVERY response — including the "no header"
			// outcome, so caches never mix origins.
			if got := resp.Header.Get("Vary"); !strings.Contains(got, "Origin") {
				t.Errorf("Vary = %q, want it to contain Origin", got)
			}
			// No credentials anywhere → never claim them.
			if got := resp.Header.Get("Access-Control-Allow-Credentials"); got != "" {
				t.Errorf("Access-Control-Allow-Credentials = %q, want empty", got)
			}
		})
	}
}

// TestCORSPreflight covers OPTIONS handling: an allowed origin gets a 204
// with the method/header allow-lists (Allow-Headers echoes the request);
// any other origin falls through to the mux like every other request.
func TestCORSPreflight(t *testing.T) {
	_, addr := newBareServer(t, Options{})
	base := "http://" + addr

	preflight := func(t *testing.T, origin, reqMethod, reqHeaders string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodOptions, base+"/api/v1/settings", nil)
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if reqMethod != "" {
			req.Header.Set("Access-Control-Request-Method", reqMethod)
		}
		if reqHeaders != "" {
			req.Header.Set("Access-Control-Request-Headers", reqHeaders)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("options: %v", err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}

	// Allowed origin + requested headers: 204, reflected origin, method list,
	// Allow-Headers echoes what the client asked for.
	resp := preflight(t, "http://wails.localhost", http.MethodPut, "content-type")
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("preflight status = %d, want 204", resp.StatusCode)
	}
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "http://wails.localhost" {
		t.Errorf("preflight ACAO = %q, want http://wails.localhost", got)
	}
	if got := resp.Header.Get("Access-Control-Allow-Methods"); !strings.Contains(got, http.MethodPut) {
		t.Errorf("Allow-Methods = %q, want it to contain PUT", got)
	}
	if got := resp.Header.Get("Access-Control-Allow-Headers"); got != "content-type" {
		t.Errorf("Allow-Headers = %q, want echo of content-type", got)
	}
	if got := resp.Header.Get("Vary"); !strings.Contains(got, "Origin") {
		t.Errorf("preflight Vary = %q, want it to contain Origin", got)
	}

	// Allowed origin, no requested headers: sane default allow-list.
	resp = preflight(t, "https://wails.localhost", http.MethodPost, "")
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("preflight (no ACRH) status = %d, want 204", resp.StatusCode)
	}
	if got := resp.Header.Get("Access-Control-Allow-Headers"); got != "Content-Type" {
		t.Errorf("Allow-Headers = %q, want Content-Type default", got)
	}

	// Disallowed origin: no preflight answer — falls through to the mux
	// (Go 1.22 patterns: OPTIONS does not match "PUT /api/v1/settings", the
	// "/" handler answers unknown /api/ paths with 404 JSON). No ACAO.
	resp = preflight(t, "http://evil.example", http.MethodPut, "content-type")
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("evil preflight ACAO = %q, want empty", got)
	}
	if resp.StatusCode == http.StatusNoContent {
		t.Errorf("evil preflight status = 204, want fall-through (404)")
	}

	// No Origin at all: same fall-through, no header.
	resp = preflight(t, "", http.MethodPut, "")
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("no-origin preflight ACAO = %q, want empty", got)
	}
}

// TestCORSVaryDynamicOrigins pins Vary handling for the allowed DYNAMIC
// origins: http and https wails.localhost (and the wails:// scheme) are each
// reflected for their own Origin, and every response declares Vary: Origin so
// a shared cache can never serve one origin's headers to another.
func TestCORSVaryDynamicOrigins(t *testing.T) {
	_, addr := newBareServer(t, Options{})
	base := "http://" + addr
	for _, origin := range wailsDesktopOrigins {
		req, err := http.NewRequest(http.MethodGet, base+"/api/v1/health", nil)
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		req.Header.Set("Origin", origin)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("do: %v", err)
		}
		resp.Body.Close()
		if got := resp.Header.Get("Access-Control-Allow-Origin"); got != origin {
			t.Errorf("Origin %q: ACAO = %q, want reflection of the dynamic origin", origin, got)
		}
		if got := resp.Header.Get("Vary"); !strings.Contains(got, "Origin") {
			t.Errorf("Origin %q: Vary = %q, want Origin", origin, got)
		}
	}
}
