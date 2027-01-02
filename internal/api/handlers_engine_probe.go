// handlers_engine_probe.go — POST /api/v1/engine/test 引擎连接探测家族(契约 §5/§6:
// 只读探测、绝不发推理请求;失败分类 网络不可达/超时/认证失败/接口不兼容)。
// 从 handlers.go 拆出(v1.0.6 批次 2:单文件职责拆分,纯移动无逻辑变更)。

package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"tokenmonitor/internal/config"
	"tokenmonitor/internal/model"
)

// ---------------------------------------------------------------------------
// Engine test (connectivity probe only, never an inference request)
// ---------------------------------------------------------------------------

// probeTimeout bounds each individual probe endpoint (§6: 3s each).
const probeTimeout = 3 * time.Second

// maxProbeBody caps how much of a probe response is read (1 MiB).
const maxProbeBody = 1 << 20

// probeEndpoints are the read-only GET probes, in order (§6). "health" is the
// gate (ok/reachable); the remaining endpoints identify capabilities.
var probeEndpoints = []struct{ name, path string }{
	{"health", "/health"},
	{"models", "/v1/models"},
	{"metrics", "/metrics"},
	{"slots", "/slots"},
	{"status", "/v1/status"},
	{"props", "/props"},
}

// capLabel maps capability names to the Chinese feature labels used in the
// partial-capability message (§5: state which features are unavailable).
var capLabel = map[string]string{
	"models":  "模型列表",
	"metrics": "实时指标",
	"slots":   "推理槽位",
	"status":  "服务状态",
	"props":   "引擎参数",
}

// probeOutcome is the result of one probe.
type probeOutcome struct {
	name string
	ok   bool   // 2xx + JSON + expected shape
	kind string // "" when ok; else "net"|"timeout"|"auth"|"incompatible"|"http"
	code int
	body []byte // raw body when the response was 2xx (≤ maxProbeBody)
}

func (h *Handler) engineTest(w http.ResponseWriter, r *http.Request) {
	var req engineTestRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			WriteError(w, http.StatusBadRequest, CodeBadRequest, "请求体不是合法 JSON")
			return
		}
	}
	baseURL := strings.TrimSpace(req.BaseURL)
	if baseURL == "" {
		baseURL = h.deps.Cfg.Get().Engine.BaseURL
	}
	if err := config.ValidateBaseURL(baseURL); err != nil {
		WriteError(w, http.StatusBadRequest, CodeConfigInvalid, "base_url: "+err.Error())
		return
	}
	if h.demoMode() {
		h.engineTestDemo(w, r, baseURL)
		return
	}
	h.engineTestReal(w, r, baseURL)
}

// engineTestDemo keeps the phase-1 behaviour for demo_mode=true (§6: demo
// mode keeps existing behaviour — probe /health only, demo notice).
func (h *Handler) engineTestDemo(w http.ResponseWriter, r *http.Request, baseURL string) {
	result := model.TestResult{DemoMode: true}
	target := strings.TrimRight(baseURL, "/") + "/health"
	client := &http.Client{Timeout: probeTimeout}
	httpReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, target, nil)
	if err != nil {
		WriteError(w, http.StatusBadRequest, CodeConfigInvalid, "base_url 无效: "+err.Error())
		return
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		result.OK = false
		result.Reachable = model.B(false)
		result.Message = "无法连接该地址。当前为演示模式,监控数据并非来自该引擎。"
		WriteJSON(w, http.StatusOK, result)
		return
	}
	defer resp.Body.Close()
	result.OK = resp.StatusCode == http.StatusOK
	result.Reachable = model.B(true)
	if resp.StatusCode == http.StatusOK {
		result.Message = "引擎地址可达(/health 返回 ok)。当前为演示模式,监控数据并非来自该引擎。"
		var body struct {
			Status  string `json:"status"`
			Model   string `json:"model"`
			Version string `json:"version"`
		}
		if json.NewDecoder(resp.Body).Decode(&body) == nil {
			result.Detail = &model.TestDetail{Status: body.Status, Model: body.Model, Version: body.Version}
		}
	} else {
		result.Message = "引擎地址有响应(HTTP " + strconv.Itoa(resp.StatusCode) + ")。当前为演示模式。"
	}
	WriteJSON(w, http.StatusOK, result)
}

// engineTestReal runs the full probe sequence (§6). /health gates ok and
// reachable; the other endpoints identify capabilities. Failures are
// classified per contract §5: 网络不可达 / 超时 / 认证失败 / 接口不兼容.
func (h *Handler) engineTestReal(w http.ResponseWriter, r *http.Request, baseURL string) {
	baseURL = strings.TrimRight(baseURL, "/")
	apiKey := strings.TrimSpace(h.deps.Cfg.APIKey())
	client := &http.Client{Timeout: probeTimeout}

	outcomes := make([]probeOutcome, 0, len(probeEndpoints))
	byName := make(map[string]probeOutcome, len(probeEndpoints))
	for _, ep := range probeEndpoints {
		o := probeEngine(r.Context(), client, baseURL, ep.name, ep.path, apiKey)
		outcomes = append(outcomes, o)
		byName[o.name] = o
	}

	result := model.TestResult{DemoMode: false}
	hl := byName["health"]

	// --- health gate -------------------------------------------------------
	switch hl.kind {
	case "net":
		result.OK, result.Reachable = false, model.B(false)
		result.Message = "网络不可达:无法连接 " + baseURL + "。请检查引擎地址,并确认引擎已启动。"
		WriteJSON(w, http.StatusOK, result)
		return
	case "timeout":
		result.OK, result.Reachable = false, model.B(false)
		result.Message = "超时:引擎未在 " + probeTimeout.String() + " 内响应。引擎可能正在加载模型,请稍后重试。"
		WriteJSON(w, http.StatusOK, result)
		return
	case "incompatible":
		result.OK, result.Reachable = false, model.B(true)
		result.Message = "接口不兼容:" + baseURL + " 的 /health 响应不是 Basalt 监控接口的 JSON 结构。"
		WriteJSON(w, http.StatusOK, result)
		return
	case "auth":
		result.OK, result.Reachable = false, model.B(true)
		result.Message = "认证失败:引擎拒绝了探测请求(401/403)。若引擎配置了 API Key,请在设置中核对。"
		WriteJSON(w, http.StatusOK, result)
		return
	case "http":
		result.OK, result.Reachable = false, model.B(true)
		if hl.code == http.StatusServiceUnavailable {
			result.Message = "服务尚未就绪(HTTP 503):引擎可能正在加载模型,请稍后重试。"
		} else {
			result.Message = "引擎有响应(HTTP " + strconv.Itoa(hl.code) + "),但 /health 未返回 status=ok。"
		}
		WriteJSON(w, http.StatusOK, result)
		return
	}
	// /health ok → ok=true, reachable=true (§6).
	result.OK = true
	result.Reachable = model.B(true)

	// --- capabilities ------------------------------------------------------
	detail := &model.TestDetail{Status: "ok", Capabilities: []string{"health"}}
	var missing []string
	authFailed := false
	for _, o := range outcomes[1:] { // everything after health
		if o.ok {
			detail.Capabilities = append(detail.Capabilities, o.name)
			continue
		}
		if o.kind == "auth" {
			authFailed = true
			continue
		}
		if label, known := capLabel[o.name]; known {
			missing = append(missing, label)
		}
	}

	// --- detail fields -----------------------------------------------------
	if hb := probeJSONObject(hl.body); hb != nil {
		if s, _ := hb["model"].(string); s != "" {
			detail.Model = s
		}
		if v, _ := hb["version"].(string); v != "" {
			detail.Version = v
		}
	}
	if detail.Model == "" {
		if mo := byName["models"]; mo.ok {
			detail.Model = firstModelID(mo.body)
		}
	}
	// §9.7 version priority: /props basalt.version → /metrics engine.version
	// → engine.lapilli.
	if p := byName["props"]; p.ok {
		if v := nestedString(p.body, "basalt", "version"); v != "" {
			detail.Version = v
		}
	}
	if detail.Version == "" {
		if me := byName["metrics"]; me.ok {
			detail.Version = firstNonEmpty(
				nestedString(me.body, "engine", "version"),
				nestedString(me.body, "engine", "lapilli"),
			)
		}
	}

	// --- message (§5/§6) ---------------------------------------------------
	parts := []string{"连接成功 · Basalt"}
	if detail.Model != "" {
		parts = append(parts, detail.Model)
	}
	switch {
	case authFailed:
		parts = append(parts, "认证失败:部分接口返回 401/403,请在设置中核对 API Key")
	case len(missing) == 0:
		parts = append(parts, "已识别实时指标和推理槽位")
	default:
		parts = append(parts, "部分功能不可用:"+strings.Join(missing, "、"))
	}
	result.Message = strings.Join(parts, " · ")
	result.Detail = detail
	WriteJSON(w, http.StatusOK, result)
}

// probeEngine issues one read-only GET probe and classifies the outcome.
func probeEngine(ctx context.Context, client *http.Client, baseURL, name, path, apiKey string) probeOutcome {
	o := probeOutcome{name: name}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+path, nil)
	if err != nil {
		o.kind = "net"
		return o
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		o.kind = classifyProbeError(err)
		return o
	}
	defer resp.Body.Close()
	o.code = resp.StatusCode

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		o.kind = "auth"
		return o
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		o.kind = "http"
		return o
	}
	// 2xx: require JSON, then verify the endpoint's expected shape.
	if ct := resp.Header.Get("Content-Type"); ct != "" && !strings.Contains(ct, "application/json") {
		o.kind = "incompatible"
		return o
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxProbeBody))
	if readErr != nil {
		o.kind = "net"
		return o
	}
	o.body = body
	if !json.Valid(body) {
		o.kind = "incompatible"
		return o
	}
	if name == "health" {
		// Shape ok iff it carries a status string; ok requires status=="ok".
		var hb struct {
			Status string `json:"status"`
		}
		if json.Unmarshal(body, &hb) != nil || hb.Status == "" {
			o.kind = "incompatible"
			return o
		}
		o.ok = hb.Status == "ok"
		if !o.ok {
			o.kind = "http" // 2xx but status != ok
		}
		return o
	}
	o.ok = probeShapeOK(name, body)
	if !o.ok {
		o.kind = "incompatible"
	}
	return o
}

// probeShapeOK checks the per-endpoint JSON shape (§6 capability detection).
func probeShapeOK(name string, body []byte) bool {
	switch name {
	case "models":
		var m map[string]json.RawMessage
		if json.Unmarshal(body, &m) != nil {
			return false
		}
		if m["data"] != nil {
			var data []json.RawMessage
			return json.Unmarshal(m["data"], &data) == nil
		}
		if m["models"] != nil {
			var models []json.RawMessage
			return json.Unmarshal(m["models"], &models) == nil
		}
		return false
	case "metrics":
		// Expect the Basalt metrics document: an "engine" section plus
		// either "totals" or "live".
		var m map[string]json.RawMessage
		if json.Unmarshal(body, &m) != nil {
			return false
		}
		_, hasEngine := m["engine"]
		_, hasTotals := m["totals"]
		_, hasLive := m["live"]
		return hasEngine && (hasTotals || hasLive)
	case "slots":
		var arr []json.RawMessage
		if json.Unmarshal(body, &arr) == nil {
			return true
		}
		var m map[string]json.RawMessage
		if json.Unmarshal(body, &m) == nil && m["slots"] != nil {
			var inner []json.RawMessage
			return json.Unmarshal(m["slots"], &inner) == nil
		}
		return false
	case "status", "props":
		var m map[string]json.RawMessage
		return json.Unmarshal(body, &m) == nil
	}
	return false
}

// classifyProbeError maps a transport error onto a probe failure kind.
func classifyProbeError(err error) string {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "timeout"
	}
	return "net"
}

// probeJSONObject decodes a probe body as a JSON object (nil when impossible).
func probeJSONObject(body []byte) map[string]any {
	var m map[string]any
	if json.Unmarshal(body, &m) != nil {
		return nil
	}
	return m
}

// nestedString walks map→map by key chain and returns the string at the leaf.
func nestedString(body []byte, keys ...string) string {
	m := probeJSONObject(body)
	if m == nil {
		return ""
	}
	var cur any = m
	for _, k := range keys {
		cm, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = cm[k]
	}
	s, _ := cur.(string)
	return s
}

// firstModelID extracts the first model id from a /v1/models body
// ({"data":[{"id":...}]} or {"models":[{"id":...}]}).
func firstModelID(body []byte) string {
	var m map[string]any
	if json.Unmarshal(body, &m) != nil {
		return ""
	}
	for _, key := range []string{"data", "models"} {
		arr, ok := m[key].([]any)
		if !ok || len(arr) == 0 {
			continue
		}
		if first, ok := arr[0].(map[string]any); ok {
			if id, _ := first["id"].(string); id != "" {
				return id
			}
		}
	}
	return ""
}

// firstNonEmpty returns the first non-empty string.
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
