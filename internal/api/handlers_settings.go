// handlers_settings.go — 设置端点(GET/PUT /api/v1/settings、
// GET /api/v1/settings/network):配置读写、NIC 缓存 overlay、热重监听与
// 采集器重建。从 handlers.go 拆出(v1.0.6 批次 2:单文件职责拆分,纯移动无逻辑变更)。

package api

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"tokenmonitor/internal/config"
	"tokenmonitor/internal/model"
)

// ---------------------------------------------------------------------------
// Settings endpoints
// ---------------------------------------------------------------------------

// netManualWait bounds the synchronous wait of the manual
// GET /api/v1/settings/network?refresh=1 enumeration/probe
// (手动刷新;冷枚举 ~733ms,给足余量但绝不允许无限挂起请求)。
const netManualWait = 3 * time.Second

// getSettings serves GET /api/v1/settings: ordinary config
// comes from the cheap Cfg.Get() — the request path NEVER enumerates OS
// adapters (the old cold endpoint cost ~733ms). NIC-address fields are
// overlaid from the background-maintained cache; a missing/stale snapshot
// triggers an async refresh. The settings page renders ordinary config
// immediately; addresses and latency arrive via GET /api/v1/settings/network.
//
// 远程脱敏（v1.0.6 契约 §3 局域网禁止泄漏绝对路径）：about.data_dir 是
// 本机绝对路径——远程客户端置空（本机设置页数据区照常显示；API Key 已由
// api_key_set/api_key_masked 脱敏，无原文泄漏）。
func (h *Handler) getSettings(w http.ResponseWriter, r *http.Request) {
	s := h.deps.Cfg.Get()
	s = h.net.overlay(s)
	h.net.ensureFresh(h.deps.Cfg)
	if !isLoopback(r) {
		s.About.DataDir = ""
	}
	WriteJSON(w, http.StatusOK, settingsResponse{Settings: s})
}

// settingsNetwork serves GET /api/v1/settings/network: the
// async NIC-address block.
//
//   - 默认(无参数):新鲜缓存直接返回;过期/缺失→后台刷新(refreshing=true),
//     同时返回现有快照(可能为过期值,UI 标注"更新中")。
//   - ?refresh=1:手动刷新——单次飞行地等待一次全新枚举(上限 netManualWait),
//     超时则回退 stale 快照并置 refreshing=true。
func (h *Handler) settingsNetwork(w http.ResponseWriter, r *http.Request) {
	refresh := r.URL.Query().Get("refresh") == "1" || r.URL.Query().Get("refresh") == "true"
	var (
		snap     *netSnap
		fresh    bool
		timedOut bool
	)
	if refresh {
		snap, fresh, timedOut = h.net.refreshNow(h.deps.Cfg, netManualWait)
	} else {
		s, f := h.net.snapshot()
		snap, fresh = s, f
		if !fresh {
			h.net.ensureFresh(h.deps.Cfg)
		}
	}
	resp := settingsNetworkResponse{
		DemoMode:   h.demoMode(),
		Refreshing: timedOut || (!fresh && h.net.isRefreshing()),
	}
	if snap != nil {
		resp.Network = snap.net
		resp.FetchedAt = snap.fetchedAt
	}
	WriteJSON(w, http.StatusOK, resp)
}

func (h *Handler) putSettings(w http.ResponseWriter, r *http.Request) {
	var patch model.SettingsPatch
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&patch); err != nil {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, "请求体不是合法 JSON")
		return
	}
	// Permission (contract §1 PUT /settings, enforced server-side): loopback
	// clients may write everything; remote clients may only change
	// appearance.theme(desktop 等其余字段一律 403,桌面行为仅本机有意义)。
	if !isLoopback(r) {
		themeOnly := patch.Appearance != nil && patch.Appearance.Theme != nil &&
			patch.Engine == nil && patch.Collection == nil && patch.Network == nil &&
			patch.DemoMode == nil && patch.Desktop == nil
		if !themeOnly {
			WriteError(w, http.StatusForbidden, CodeForbiddenRemote, "仅允许从本机(127.0.0.1)修改除外观主题外的设置")
			return
		}
	}
	// Capture the pre-patch listen identity BEFORE the patch mutates+persists
	// the config, so a failed hot re-listen can roll the persisted network
	// block back to the address that is STILL being served (config == listener
	// invariant). Get() is the cheap read (no NIC enumeration).
	prev := h.deps.Cfg.Get()
	// ApplyPatchEx: validate+persist+分类生效效果(PatchEffect)。RListen/Rebuild/
	// NetEnum 均为严格值比较——同值补丁不触发重监听/采集器重建/网络重枚举。
	settings, eff, err := h.deps.Cfg.ApplyPatchEx(patch)
	if err != nil {
		var ve *config.ValidationError
		if errors.As(err, &ve) {
			WriteError(w, http.StatusBadRequest, CodeConfigInvalid, ve.Field+": "+ve.Message)
			return
		}
		// 非校验类失败(配置序列化/写盘等):细节进日志,不透传内部错误。
		log.Printf("保存设置失败: %v", err)
		WriteError(w, http.StatusInternalServerError, CodeInternal, "设置保存失败,请重试")
		return
	}
	// 响应的 restart_required 沿用历史语义:RestartRequired || RListen
	// (监听地址变更前需重启;热重监听成功后清零)。
	restart := eff.RestartRequired || eff.RListen
	// Safe hot re-listen for network.port / network.bind_address.
	// eff.RListen is true exactly when the effective listen address changed
	// (strict value comparison). Flow: config validated+persisted →
	// bind the NEW listener → swap → SSE relisten frame + desktop-proxy
	// hook → drain the old generation. On ANY failure the old listener
	// keeps serving and the config rolls back: a busy port never tears the
	// process down.
	hotAddr := ""
	if eff.RListen && h.deps.Relisten != nil {
		newAddr := eff.ListenAddr
		cur := ""
		if h.deps.CurrentAddr != nil {
			cur = h.deps.CurrentAddr()
		}
		switch {
		case cur == "":
			// No listener identity (unit-test env / not serving yet):
			// keep the restart_required semantics (no hot re-listen target).
		case cur == newAddr:
			restart = false // already listening there (concurrent identical patch)
		default:
			if rerr := h.deps.Relisten(newAddr); rerr != nil {
				h.rollbackListenConfig(prev)
				var pierr *PortInUseError
				if errors.As(rerr, &pierr) {
					WriteError(w, http.StatusConflict, CodePortInUse,
						"监听地址 "+newAddr+" 已被占用,已保留原监听地址 "+cur)
					return
				}
				log.Printf("监听切换失败(%s): %v", newAddr, rerr)
				WriteError(w, http.StatusInternalServerError, CodeInternal,
					"监听地址切换失败,已保留原监听地址 "+cur)
				return
			}
			restart = false
			hotAddr = newAddr
		}
	}
	// Keep the NIC-address cache consistent — seed it with the freshly
	// enumerated block ApplyPatch just computed (no second enumeration);
	// unrelated patches leave the cached snapshot valid (ensureFresh is a
	// no-op while fresh).
	if patch.Network != nil {
		h.net.seed(settings.Network)
	} else {
		h.net.ensureFresh(h.deps.Cfg)
	}
	if h.deps.SSE != nil {
		h.deps.SSE.NotifySettingsChanged(settings)
	}
	// 采集器重建:eff.Rebuild 为 config 层的严格分类(demo↔real 切换、real 模式
	// 下 base_url/api_key/slots_interval 实际值变化);同值补丁不重建,间隔类
	// 变更也无需重建(hub 每轮循环重读)。
	if eff.Rebuild && h.deps.ReloadCollector != nil {
		h.deps.ReloadCollector()
	}
	note := ""
	if hotAddr != "" {
		note = "监听地址已热更新: http://" + hotAddr
	} else if restart {
		note = "监听端口/地址将在下次启动时生效"
	}
	if eff.Rebuild {
		if note != "" {
			note += ";"
		}
		note += "采集设置已生效"
	}
	WriteJSON(w, http.StatusOK, settingsPutResponse{Settings: settings, RestartRequired: restart, Note: note})
}

// rollbackListenConfig restores the pre-patch listen address after a failed
// hot re-listen (「原配置保持有效」— the persisted config must keep describing
// the listener that is still serving). The compensating
// patch carries values that were valid moments ago, so validation cannot
// fail; a persistence error here is logged, not surfaced (the response
// already explains the re-listen failure).
func (h *Handler) rollbackListenConfig(prev model.Settings) {
	port, bind := prev.Network.Port, prev.Network.BindAddress
	if _, _, err := h.deps.Cfg.ApplyPatch(model.SettingsPatch{
		Network: &model.PatchNetwork{Port: &port, BindAddress: &bind},
	}); err != nil {
		log.Printf("回滚监听配置失败(新配置保留,重启后生效): %v", err)
	}
}
