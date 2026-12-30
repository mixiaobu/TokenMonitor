// reconnect.go — connection state machine and backoff (contract §4).
//
// States: connecting / online / partial / unavailable / auth_failed /
// timeout / incompatible / reconnecting. They surface through
// EngineStatus.Online + LastError (the frontend renders the matching Chinese
// label); this file owns the derivation, the consecutive-failure backoff
// (1s/2s/5s/10s/15s, capped) and OfflineSince bookkeeping.
//
// Red-line behavior while disconnected: the last snapshot and historical
// totals are KEPT (nothing is zeroed, no speed is fabricated); the UI shows
// 数据不可用/— through Online=false + LastError + the retained cache.
package basalt

import (
	"fmt"
	"time"
)

// ConnState is one node of the connection state machine.
type ConnState string

const (
	// StateConnecting: collector started, first fetch not yet completed.
	StateConnecting ConnState = "connecting"
	// StateOnline: /metrics and /slots both healthy.
	StateOnline ConnState = "online"
	// StatePartial: /metrics healthy but another endpoint is failing
	// (degraded — core data still flows, Online stays true).
	StatePartial ConnState = "partial"
	// StateUnavailable: never reached the engine; fetches keep failing.
	StateUnavailable ConnState = "unavailable"
	// StateAuthFailed: engine answered 401/403 — API key missing/wrong.
	StateAuthFailed ConnState = "auth_failed"
	// StateTimeout: fetches exceed the endpoint deadline.
	StateTimeout ConnState = "timeout"
	// StateIncompatible: engine answers 2xx but the body is not the
	// expected JSON shape (wrong service, schema drift).
	StateIncompatible ConnState = "incompatible"
	// StateReconnecting: was online, lost the engine, retrying with
	// backoff.
	StateReconnecting ConnState = "reconnecting"
)

// Online reports whether the derived state counts as connected (frontend
// 在线/部分可用). Partial keeps Online=true: core metrics still flow.
func (s ConnState) Online() bool { return s == StateOnline || s == StatePartial }

// backoffSchedule: consecutive-failure delays, capped at the last entry
// (contract §4: 1s/2s/5s/10s/15s 封顶).
var backoffSchedule = []time.Duration{
	1 * time.Second,
	2 * time.Second,
	5 * time.Second,
	10 * time.Second,
	15 * time.Second,
}

// backoffDelay returns the delay after `failures` consecutive failures.
func backoffDelay(failures int) time.Duration {
	if failures <= 0 {
		return 0
	}
	idx := failures - 1
	if idx >= len(backoffSchedule) {
		idx = len(backoffSchedule) - 1
	}
	return backoffSchedule[idx]
}

// endpointHealth tracks one polled endpoint's liveness and backoff.
type endpointHealth struct {
	tried    bool        // at least one attempt made
	ok       bool        // most recent attempt succeeded
	failures int         // consecutive failures (drives backoff)
	nextTry  time.Time   // earliest next attempt; zero = eligible now
	lastErr  *FetchError // typed error of the most recent failure
}

// applyOutcome records one attempt result and schedules the next try.
func (h *endpointHealth) applyOutcome(ok bool, fe *FetchError, now time.Time) {
	h.tried = true
	h.ok = ok
	if ok {
		h.failures = 0
		h.lastErr = nil
		h.nextTry = time.Time{}
		return
	}
	h.failures++
	h.lastErr = fe
	h.nextTry = now.Add(backoffDelay(h.failures))
}

// eligible reports whether a new attempt may start at `now`.
func (h *endpointHealth) eligible(now time.Time) bool {
	return !h.tried || now.After(h.nextTry) || now.Equal(h.nextTry)
}

// connTracker derives the connection state from per-endpoint health.
type connTracker struct {
	state ConnState

	everOnline   bool      // ever reached online/partial (restart vs first connect)
	offlineSince time.Time // when the engine was last lost; zero while connected

	metrics endpointHealth
	slots   endpointHealth
}

// newConnTracker starts in StateConnecting.
func newConnTracker() connTracker {
	return connTracker{state: StateConnecting}
}

// apply recomputes the derived state after an endpoint outcome changed and
// maintains the Online edge bookkeeping (everOnline / offlineSince).
func (t *connTracker) apply(now time.Time) {
	switch {
	case !t.metrics.tried:
		t.state = StateConnecting
	case t.metrics.ok:
		if t.slots.tried && !t.slots.ok {
			t.state = StatePartial
		} else {
			t.state = StateOnline
		}
	default:
		// metrics failed — classify by error kind.
		switch {
		case t.metrics.lastErr != nil && t.metrics.lastErr.Kind == ErrAuth:
			t.state = StateAuthFailed
		case t.metrics.lastErr != nil && t.metrics.lastErr.Kind == ErrTimeout:
			t.state = StateTimeout
		case t.metrics.lastErr != nil && t.metrics.lastErr.Kind == ErrIncompatible:
			t.state = StateIncompatible
		case t.everOnline:
			t.state = StateReconnecting
		default:
			t.state = StateUnavailable
		}
	}

	if t.state.Online() {
		t.everOnline = true
		t.offlineSince = time.Time{} // recovered: drop the offline anchor
	} else if t.everOnline && t.offlineSince.IsZero() {
		// Lost a previously-connected engine: anchor the offline window.
		t.offlineSince = now
	}
}

// statusFields renders the state into EngineStatus display fields:
// Online + LastError (Chinese, display-safe). offlineSince is returned as
// unix ms (0 = not offline).
func (t *connTracker) statusFields() (online bool, lastError *string, offlineSinceMS int64) {
	online = t.state.Online()
	switch t.state {
	case StateOnline:
		// lastError stays nil
	case StatePartial:
		msg := "部分接口不可用"
		if t.slots.lastErr != nil {
			msg += ":" + t.slots.lastErr.Msg
		} else if t.metrics.lastErr != nil {
			msg += ":" + t.metrics.lastErr.Msg
		}
		lastError = &msg
	case StateConnecting:
		msg := "正在连接引擎…"
		lastError = &msg
	case StateUnavailable:
		msg := "引擎不可达"
		if t.metrics.lastErr != nil {
			msg += ":" + t.metrics.lastErr.Msg
		}
		lastError = &msg
	case StateAuthFailed:
		msg := "认证失败(401/403):请检查 API Key"
		lastError = &msg
	case StateTimeout:
		msg := "连接超时"
		lastError = &msg
	case StateIncompatible:
		msg := "接口不兼容:响应结构异常"
		if t.metrics.lastErr != nil {
			msg += ":" + t.metrics.lastErr.Msg
		}
		lastError = &msg
	case StateReconnecting:
		msg := "连接断开,正在重连…"
		if t.metrics.lastErr != nil {
			msg += ":" + t.metrics.lastErr.Msg
		}
		lastError = &msg
	}
	if !online && !t.offlineSince.IsZero() {
		offlineSinceMS = t.offlineSince.UnixMilli()
	}
	return online, lastError, offlineSinceMS
}

// String implements fmt.Stringer for logging/tests.
func (t *connTracker) String() string {
	if t.metrics.lastErr != nil {
		return fmt.Sprintf("%s(%s)", t.state, t.metrics.lastErr.Kind)
	}
	return string(t.state)
}
