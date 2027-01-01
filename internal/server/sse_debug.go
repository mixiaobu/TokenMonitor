package server

// SSE 验证诊断端点:GET /api/v1/debug/sse 暴露 SSEHub 的连接代数与丢帧
// 计数(隐藏恢复/路由切换/断线重连压测的观察钩子)。与 /api/v1/debug/runtime
// 同级常驻:只读、无敏感数据、不需 TOKENMONITOR_DEBUG 门控。

import (
	"net/http"

	"tokenmonitor/internal/api"
)

// registerSSEDebug mounts the SSE diagnostics route on mux. hub is never nil
// (server.New always builds one); the nil guard keeps the route safe for
// minimal test wiring.
func registerSSEDebug(mux *http.ServeMux, hub *SSEHub) {
	mux.HandleFunc("GET /api/v1/debug/sse", func(w http.ResponseWriter, _ *http.Request) {
		if hub == nil {
			api.WriteJSON(w, http.StatusOK, map[string]any{
				"clients":           0,
				"connections_total": 0,
				"dropped_frames":    0,
			})
			return
		}
		s := hub.Stats()
		api.WriteJSON(w, http.StatusOK, map[string]any{
			"clients":           s.Clients,
			"connections_total": s.ConnectionsTotal,
			"dropped_frames":    s.DroppedFrames,
		})
	})
}
