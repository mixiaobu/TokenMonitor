package server

// summary 阶段计时诊断端点:GET /api/v1/debug/slowlog 暴露 summary/
// overview 全链路与采集器锁等待的环形缓冲计时(契约 R2 §4)。注入模式
// 与 WindowState/WindowControl 一致(app 层经 Options.SlowLog 接线);
// 只读、无敏感数据(不记 API Key/请求正文/URL),常驻不需门控。

import (
	"net/http"

	"tokenmonitor/internal/api"
)

// registerSlowLogDebug mounts the slowlog route on mux. slowLog nil →
// HTTP 501 (the endpoint exists but nothing is wired to feed it).
func registerSlowLogDebug(mux *http.ServeMux, slowLog func() any) {
	mux.HandleFunc("GET /api/v1/debug/slowlog", func(w http.ResponseWriter, _ *http.Request) {
		if slowLog == nil {
			api.WriteError(w, http.StatusNotImplemented, api.CodeInternal, "slowlog 未接线(app 层未注入 SlowLog)")
			return
		}
		api.WriteJSON(w, http.StatusOK, slowLog())
	})
}
