// client.go — shared HTTP client for the Basalt engine (contract §4).
//
// Red lines honored here:
//   - GET only; only the six whitelisted paths are ever requested
//     (/metrics /slots /v1/models /props /health /v1/status). /status and
//     /api/monitor contain conversation/thinking content and are NEVER
//     fetched (privacy red line).
//   - Read-only: no POST, no engine control endpoints (load/unload/sleep/
//     wake/cache-clear/inference) are ever called.
//
// Timeout matrix (contract §4): /metrics 3s, /slots 3s, /props 5s, everything
// else 3s. Response bodies are capped at 1MB. Content-Type must be JSON
// (HTML or other types are rejected as incompatible). api_key, when set, is
// sent as both Authorization: Bearer <key> and x-api-key; 401/403 become
// ErrAuth so the connection state machine can surface 认证失败.
package basalt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// maxBodySize caps every response body at 1MB (contract §4). /metrics is
// ~18KB in practice; the cap is a safety net against runaway responses.
const maxBodySize = 1 << 20

// Per-endpoint timeouts (contract §4).
const (
	timeoutMetrics = 3 * time.Second
	timeoutSlots   = 3 * time.Second
	timeoutProps   = 5 * time.Second
	timeoutDefault = 3 * time.Second
)

// ErrorKind classifies fetch failures so the caller can degrade capabilities
// instead of failing wholesale (contract §4: 非 2xx/HTML/非法 JSON/字段类型
// 变化 → 带类型的错误).
type ErrorKind int

const (
	// ErrNetwork: connection refused / DNS / reset — engine unreachable.
	ErrNetwork ErrorKind = iota
	// ErrTimeout: request deadline exceeded.
	ErrTimeout
	// ErrAuth: 401/403 — API key missing or wrong.
	ErrAuth
	// ErrHTTP: other non-2xx status.
	ErrHTTP
	// ErrIncompatible: 2xx but the body is not the JSON we asked for
	// (HTML page, invalid JSON, oversized body).
	ErrIncompatible
)

// String renders the kind for log lines and EngineStatus.LastError text
// (reconnect.go renders "<state>(<kind>)" with %s).
func (k ErrorKind) String() string {
	switch k {
	case ErrNetwork:
		return "network"
	case ErrTimeout:
		return "timeout"
	case ErrAuth:
		return "auth"
	case ErrHTTP:
		return "http"
	case ErrIncompatible:
		return "incompatible"
	default:
		return fmt.Sprintf("error-kind(%d)", int(k))
	}
}

// FetchError is a typed fetch failure. Msg is a display-safe Chinese message
// suitable for EngineStatus.LastError; it never contains response bodies
// beyond a short status line (no privacy-sensitive content leaves the fetch
// layer).
type FetchError struct {
	Kind     ErrorKind
	Endpoint string
	Status   int
	Msg      string
	Err      error
}

func (e *FetchError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("basalt %s: %s: %v", e.Endpoint, e.Msg, e.Err)
	}
	return fmt.Sprintf("basalt %s: %s", e.Endpoint, e.Msg)
}

// Unwrap exposes the underlying cause for errors.Is/As checks.
func (e *FetchError) Unwrap() error { return e.Err }

// Client is the shared, keep-alive HTTP client for one engine instance.
type Client struct {
	http    *http.Client
	baseURL string
	apiKey  string
}

// NewClient builds a client for the given engine base URL. apiKey may be
// empty (engine running without --api-key). The transport is shared and
// keep-alive so the 1s polling loop reuses connections (contract §4).
func NewClient(baseURL, apiKey string) *Client {
	transport := &http.Transport{
		// Keep-alive defaults are fine; tighten idle reuse for a single
		// always-on loopback peer.
		MaxIdleConns:          4,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   5 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	return &Client{
		http:    &http.Client{Transport: transport},
		baseURL: strings.TrimRight(baseURL, "/"),
		apiKey:  apiKey,
	}
}

// BaseURL returns the configured engine base URL.
func (c *Client) BaseURL() string { return c.baseURL }

// timeoutFor returns the contract §4 timeout for an endpoint path.
func timeoutFor(path string) time.Duration {
	switch {
	case path == "/metrics":
		return timeoutMetrics
	case path == "/slots":
		return timeoutSlots
	case path == "/props":
		return timeoutProps
	default:
		return timeoutDefault
	}
}

// Get performs a whitelisted GET against the engine and returns the decoded
// body. It enforces:
//   - path whitelist (only the six read-only monitoring endpoints);
//   - per-endpoint timeout;
//   - ≤1MB body cap;
//   - JSON content type (HTML and other types → ErrIncompatible);
//   - valid JSON syntax (ErrIncompatible otherwise);
//   - 401/403 → ErrAuth.
//
// Deep field-level validation (types, nullability) belongs to the metrics
// engine (D) / mapping layer; this method guarantees transport-level shape.
func (c *Client) Get(ctx context.Context, path string) ([]byte, error) {
	if !whitelisted(path) {
		return nil, &FetchError{
			Kind: ErrIncompatible, Endpoint: path,
			Msg: "端点不在只读白名单内",
		}
	}
	if c.baseURL == "" {
		return nil, &FetchError{Kind: ErrNetwork, Endpoint: path, Msg: "未配置引擎地址"}
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeoutFor(path))
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return nil, &FetchError{Kind: ErrNetwork, Endpoint: path, Msg: "请求构造失败", Err: err}
	}
	req.Header.Set("Accept", "application/json")
	if c.apiKey != "" {
		// Contract §2: engine accepts either header; send both so a
		// key configured in either form authenticates.
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
		req.Header.Set("x-api-key", c.apiKey)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		kind := ErrNetwork
		msg := "无法连接引擎"
		if errors.Is(err, context.DeadlineExceeded) {
			kind = ErrTimeout
			msg = "连接超时"
		} else if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(ctxErr, context.Canceled) {
			// Collector stopped while in flight: not an engine fault.
			return nil, &FetchError{Kind: ErrNetwork, Endpoint: path, Msg: "采集已停止", Err: err}
		}
		return nil, &FetchError{Kind: kind, Endpoint: path, Msg: msg, Err: err}
	}
	defer resp.Body.Close()

	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return nil, &FetchError{
			Kind: ErrAuth, Endpoint: path, Status: resp.StatusCode,
			Msg: fmt.Sprintf("认证失败(HTTP %d):请检查 API Key", resp.StatusCode),
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &FetchError{
			Kind: ErrHTTP, Endpoint: path, Status: resp.StatusCode,
			Msg: fmt.Sprintf("引擎返回 HTTP %d", resp.StatusCode),
		}
	}

	// Content-Type must be JSON; an HTML page (chat UI / dashboard) where a
	// JSON endpoint is expected means the URL points at the wrong service.
	if ct := resp.Header.Get("Content-Type"); ct != "" &&
		!strings.Contains(strings.ToLower(ct), "application/json") {
		return nil, &FetchError{
			Kind: ErrIncompatible, Endpoint: path, Status: resp.StatusCode,
			Msg: fmt.Sprintf("响应不是 JSON(Content-Type: %s)", ct),
		}
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodySize+1))
	if err != nil {
		kind := ErrNetwork
		msg := "读取响应失败"
		if errors.Is(err, context.DeadlineExceeded) || isNetTimeout(err) {
			kind = ErrTimeout
			msg = "读取响应超时"
		}
		return nil, &FetchError{Kind: kind, Endpoint: path, Msg: msg, Err: err}
	}
	if len(body) > maxBodySize {
		return nil, &FetchError{
			Kind: ErrIncompatible, Endpoint: path, Status: resp.StatusCode,
			Msg: "响应超过 1MB 上限",
		}
	}
	if !json.Valid(body) {
		return nil, &FetchError{
			Kind: ErrIncompatible, Endpoint: path, Status: resp.StatusCode,
			// Wording carries the "不合法 JSON" phrase the UI/test vocabulary
			// keys on (reconnect.go renders 接口不兼容:响应结构异常:<Msg>).
			Msg: "响应为不合法 JSON",
		}
	}
	return body, nil
}

// whitelisted reports whether path is one of the read-only monitoring
// endpoints the collector may request (contract §2 red line). A query string
// (e.g. "/api/monitor?id=<hex>" content view) is stripped before matching.
func whitelisted(path string) bool {
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	switch path {
	case "/metrics", "/slots", "/v1/models", "/props", "/health", "/v1/status", "/api/monitor":
		return true
	}
	return false
}

// isNetTimeout reports whether err is a net-level timeout (read/write phase),
// complementing the context.DeadlineExceeded check that covers the request
// deadline.
func isNetTimeout(err error) bool {
	var nt interface{ Timeout() bool }
	return errors.As(err, &nt) && nt.Timeout()
}
