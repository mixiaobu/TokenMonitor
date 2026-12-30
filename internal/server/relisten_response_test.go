// Regression coverage for Agent D bug #1 (Phase 7): the request that TRIGGERS
// a re-listen must still get its response.
//
// A settings PUT that changes the port/bind calls Server.Relisten, and the PUT
// response has to reach the client. Before the async-drain fix, Relisten shut
// the OLD http.Server down SYNCHRONOUSLY while the triggering handler — an
// in-flight request ON that very server — was still blocked inside Relisten.
// oldSrv.Shutdown therefore waited for the request it was draining, hit
// relistenShutdownTimeout, and force-closed the connection before the handler
// wrote anything: the client saw ECONNRESET / a truncated body and the frontend
// popped a spurious error toast on every port/bind switch (and every relisten
// paid the full 1s shutdown timeout). The fix moves the drain into a background
// goroutine (server.go Relisten) so the response flushes on the old server
// first while the generation winds down.
//
// This test mirrors putSettings exactly: a handler that calls Relisten and THEN
// writes its response on the (old) server serving it. With the bug the client
// gets a reset connection; with the fix it gets the intact 200.
package server

import (
	"io"
	"net/http"
	"testing"
	"time"
)

func TestRelistenDoesNotCutInflightResponse(t *testing.T) {
	s, addr := newBareServer(t, Options{})
	target := freeAddr(t)

	// Registered after the server is already serving (same package, and the
	// health probe inside newBareServer established the happens-before edge, so
	// there is no concurrent mux access). Mirrors putSettings: Relisten first,
	// response second — on the OLD server that Relisten is draining.
	s.mux.HandleFunc("GET /cut-test", func(w http.ResponseWriter, r *http.Request) {
		if err := s.Relisten(target); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})

	// A generous timeout: with the bug the connection is force-closed ~1.15s in
	// (drain grace + shutdown timeout) and the client errors out well before 5s.
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get("http://" + addr + "/cut-test")
	if err != nil {
		t.Fatalf("in-flight response was cut by Relisten's drain (bug #1 regression): %v", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading response body (truncated by a forced close?): %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", resp.StatusCode, body)
	}
	if string(body) != `{"ok":true}` {
		t.Fatalf("body = %q, want %q", body, `{"ok":true}`)
	}

	// The NEW generation must be serving now (relisten actually happened).
	if !waitHealth(t, "http://"+target+"/api/v1/health", 3*time.Second) {
		t.Errorf("new port %s not healthy after relisten", target)
	}
	// And the OLD port must refuse (listener closed synchronously, no residue).
	if !dialRefused(t, addr, 2*time.Second) {
		t.Errorf("old port %s still accepting after relisten — listener residue", addr)
	}
}
