// Runtime debug endpoints: resource counters and desktop window state/control
// for the automated hide/show and background validation runs.
//
// Unlike /api/v1/debug/stats (debug.go, gated by TOKENMONITOR_DEBUG=1)
// these routes are ALWAYS registered: the verification scripts drive a
// normal release build. The surface carries no secrets, but it is
// loopback-only (contract R3 §6, release default): the GETs expose
// runtime/memory/window state of THIS machine and the POST drives the
// desktop window that only exists here — remote callers get 403
// forbidden_remote.
package server

import (
	"encoding/json"
	"net"
	"net/http"
	"runtime"
	"strings"
	"time"

	"tokenmonitor/internal/api"
)

// registerRuntimeDebug mounts the runtime/window debug routes on mux.
//
//	windowState / windowControl are the app-layer injections declared on
//
// Options:
//
//	WindowState  func() (state string, minimized bool)
//	  state is "visible" | "hidden" (the window state machine of the tray
//	  feature). nil → GET answers the placeholder {"state":"unknown"}.
//	WindowControl func(action string) bool
//	  action is "show" | "hide" | "toggle"; the return value reports whether
//	  the action was applied (false = the state machine rejected it, e.g.
//	  during Exiting). nil → POST answers HTTP 501.
//
// Permissions (contract R3 §6, release default): the whole debug surface is
// loopback-only — GETs expose this machine's runtime/window state, POST
// mutates the DESKTOP window which only exists here. Remote callers get
// 403 forbidden_remote, the same rule as PUT /settings and the cleanup
// POSTs (api.CodeForbiddenRemote).
func registerRuntimeDebug(mux *http.ServeMux, windowState func() (string, bool), windowControl func(string) bool) {
	mux.HandleFunc("GET /api/v1/debug/runtime", func(w http.ResponseWriter, r *http.Request) {
		if !requireLoopbackDebug(w, r) {
			return
		}
		var ms runtime.MemStats
		// ReadMemStats stops the world briefly. These endpoints are meant
		// for low-frequency verification sampling (seconds apart), never a
		// hot path — the pause is acceptable there.
		runtime.ReadMemStats(&ms)
		api.WriteJSON(w, http.StatusOK, map[string]any{
			"goroutines":       runtime.NumGoroutine(),
			"heap_alloc_bytes": ms.HeapAlloc,
			"sys_bytes":        ms.Sys,
			"num_gc":           ms.NumGC,
			"mallocs":          ms.Mallocs,
			"frees":            ms.Frees,
			"num_cgo_calls":    runtime.NumCgoCall(),
			"ts":               time.Now().UnixMilli(),
		})
	})

	mux.HandleFunc("GET /api/v1/debug/window", func(w http.ResponseWriter, r *http.Request) {
		if !requireLoopbackDebug(w, r) {
			return
		}
		if windowState == nil {
			// Placeholder shape asserted by runtime_debug_test.go until the
			// app layer wires the tray state machine in.
			api.WriteJSON(w, http.StatusOK, map[string]any{"state": "unknown"})
			return
		}
		state, minimized := windowState()
		api.WriteJSON(w, http.StatusOK, map[string]any{
			"state":     state,
			"minimized": minimized,
		})
	})

	mux.HandleFunc("POST /api/v1/debug/window", func(w http.ResponseWriter, r *http.Request) {
		if !isLoopbackRemote(r) {
			api.WriteError(w, http.StatusForbidden, api.CodeForbiddenRemote, "仅允许从本机(127.0.0.1)控制桌面窗口")
			return
		}
		if windowControl == nil {
			api.WriteError(w, http.StatusNotImplemented, api.CodeInternal, "窗口控制未接线(app 层未注入 WindowControl)")
			return
		}
		var body struct {
			Action string `json:"action"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			api.WriteError(w, http.StatusBadRequest, api.CodeBadRequest, "请求体不是合法 JSON")
			return
		}
		switch body.Action {
		case "show", "hide", "toggle":
		default:
			api.WriteError(w, http.StatusBadRequest, api.CodeBadRequest, "action 必须为 show|hide|toggle")
			return
		}
		ok := windowControl(body.Action)
		api.WriteJSON(w, http.StatusOK, map[string]any{"ok": ok, "action": body.Action})
	})
}

// isLoopbackRemote reports whether the request comes from the local machine.
// Mirrors api.isLoopback (unexported there); kept local because the server
// package must not grow a dependency on api internals for one check.
func isLoopbackRemote(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return host == "127.0.0.1" || host == "::1" || strings.EqualFold(host, "localhost")
}

// requireLoopbackDebug is the loopback gate shared by every /api/v1/debug/*
// route (contract R3 §6, release default): the debug surface carries runtime
// counters, window state/control and connection diagnostics of THIS machine
// only, so a non-loopback caller gets the contract 403 shape (code
// forbidden_remote) instead of a payload. Returns true when the request may
// proceed.
func requireLoopbackDebug(w http.ResponseWriter, r *http.Request) bool {
	if isLoopbackRemote(r) {
		return true
	}
	api.WriteError(w, http.StatusForbidden, api.CodeForbiddenRemote, "仅允许从本机(127.0.0.1)访问诊断接口")
	return false
}
