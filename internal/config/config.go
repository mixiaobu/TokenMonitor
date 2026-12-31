// Package config handles TokenMonitor settings: defaults, persistence
// (%APPDATA%\TokenMonitor\config.json), validation, API-key masking and
// network interface enumeration (docs/api-contract.md §0 Settings,
// docs/architecture.md §6).
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"tokenmonitor/internal/model"
)

// AppName is the product name (also used for the data directory).
const AppName = "TokenMonitor"

// Version is the application version reported by /api/v1/health and Settings.about.
// 统一版本来源:构建资源(build/windows/info.json / wails.json info)与前端
// package.json 的版本值与此保持一致;applyDefaults 每次加载都会用本常量覆盖
// About.Version,确保旧配置文件不会把旧版本号带进「关于」页。
const Version = "1.0.4"

// Default values (contract §0 Settings).
const (
	DefaultPort               = 9191
	DefaultEngineIntervalMS   = 1000
	DefaultHardwareIntervalMS = 2000
	DefaultSlotsIntervalMS    = 1000
	DefaultRequestRetention   = 30
	DefaultHistoryRetention   = 366
	DefaultBindAddress        = "0.0.0.0"
	DefaultBaseURL            = "http://127.0.0.1:9091"
)

// ValidationError reports an invalid settings field. Field holds the JSON
// path (e.g. "collection.engine_interval_ms"); Message is human-readable
// (Chinese, per contract error format).
type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string {
	if e.Field == "" {
		return e.Message
	}
	return e.Field + ": " + e.Message
}

// DataDir returns %APPDATA%\TokenMonitor (fallback: ~/.tokenmonitor).
func DataDir() string {
	if appData := os.Getenv("APPDATA"); appData != "" {
		return filepath.Join(appData, AppName)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".", ".tokenmonitor")
	}
	return filepath.Join(home, ".tokenmonitor")
}

// ConfigPath returns the full path of config.json inside dir.
func ConfigPath(dir string) string { return filepath.Join(dir, "config.json") }

// Default returns the default settings with runtime-computed network fields
// filled in (local/lan URLs, interfaces).
func Default() model.Settings {
	s := model.Settings{
		Engine: model.EngineSettings{
			Type:    "basalt",
			BaseURL: DefaultBaseURL,
		},
		Collection: model.CollectionConfig{
			EngineIntervalMS:     DefaultEngineIntervalMS,
			HardwareIntervalMS:   DefaultHardwareIntervalMS,
			SlotsIntervalMS:      DefaultSlotsIntervalMS,
			RequestRetentionDays: DefaultRequestRetention,
			HistoryRetentionDays: DefaultHistoryRetention,
		},
		Network: model.NetworkConfig{
			LANEnabled:  true,
			Port:        DefaultPort,
			BindAddress: DefaultBindAddress,
		},
		Appearance: model.AppearanceConfig{Theme: "system"},
		Desktop: model.DesktopConfig{
			CloseToTray:    true,  // 关闭窗口时收起到托盘(默认开)
			StartMinimized: false, // 启动时不最小化(默认关)
		},
		About: model.AboutInfo{
			Name:    AppName,
			Version: Version,
			DataDir: DataDir(),
		},
	}
	RefreshNetwork(&s, "")
	return s
}

// Store is a concurrency-safe settings store backed by config.json.
// The API key lives in the file but is never exposed through Get(); only the
// masked form and the api_key_set flag are.
type Store struct {
	mu     sync.RWMutex
	path   string
	dir    string
	set    model.Settings
	apiKey string
}

// persisted is the on-disk shape: settings plus the raw API key.
type persisted struct {
	model.Settings
	APIKey string `json:"api_key,omitempty"`
}

// NewStore creates a store for dir (config.json inside it) without reading.
func NewStore(dir string) *Store {
	return &Store{dir: dir, path: filepath.Join(dir, "config.json")}
}

// Load reads config.json, creating it with defaults when missing.
// It returns the settings with masked key + computed network fields.
func (s *Store) Load() (model.Settings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return model.Settings{}, fmt.Errorf("创建数据目录失败: %w", err)
	}

	data, err := os.ReadFile(s.path)
	if err == nil {
		// 容忍 UTF-8 BOM(PowerShell 5.1 的 Set-Content -Encoding UTF8 等工具
		// 存盘会带上;应用自己写的文件无 BOM)。不去除则 Unmarshal 报
		// "invalid character",假「配置文件损坏」→ main 回退 Reset(默认设置)
		// → 端口回默认值,与已运行实例冲突弹消息框阻塞进程。
		data = trimUTF8BOM(data)
		var p persisted
		if jerr := json.Unmarshal(data, &p); jerr != nil {
			return model.Settings{}, fmt.Errorf("配置文件损坏 (%s): %w", s.path, jerr)
		}
		s.set = p.Settings
		s.apiKey = p.APIKey
		s.set.About.DataDir = s.dir
		s.applyDefaults()
		// 升级归一化(幂等,合并一次写回):
		// 1. 正式版始终真实采集——旧配置遗留的 demo_mode=true 归一化为 false
		//    (字段仅为旧配置与 Settings API 兼容保留);
		// 2. desktop 块(v1.0.4)在旧配置磁盘 JSON 中可能整块缺失或块内缺键,
		//    缺失字段按默认值补齐(close_to_tray 默认 true 不能靠 json.Unmarshal
		//    的 bool 零值,须按原始 JSON 键存在性检测,见 desktopFillMissing)。
		// 磁盘已是目标状态时不写盘。
		needWrite := false
		if s.set.DemoMode {
			s.set.DemoMode = false
			log.Printf("config: 旧配置 demo_mode=true 已归一化为真实采集模式(%s)", s.path)
			needWrite = true
		}
		if desktopFillMissing(&s.set, data) {
			log.Printf("config: 旧配置 desktop 缺失字段已补齐默认值(%s)", s.path)
			needWrite = true
		}
		if needWrite {
			if err := s.writeLocked(); err != nil {
				return model.Settings{}, err
			}
		}
	} else if errors.Is(err, os.ErrNotExist) {
		s.set = Default()
		s.set.About.DataDir = s.dir
		if err := s.writeLocked(); err != nil {
			return model.Settings{}, err
		}
	} else {
		return model.Settings{}, fmt.Errorf("读取配置文件失败: %w", err)
	}

	RefreshNetwork(&s.set, s.apiKey)
	return s.masked(), nil
}

// Reset restores the in-memory settings to defaults (used at startup when
// config.json is corrupt and Load() failed, so the app still runs).
func (s *Store) Reset() model.Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.set = Default()
	s.set.About.DataDir = s.dir
	s.apiKey = ""
	RefreshNetwork(&s.set, "")
	return s.masked()
}

// applyDefaults fills zero fields (older config files) and clamps ranges.
func (s *Store) applyDefaults() {
	if s.set.Engine.Type == "" {
		s.set.Engine.Type = "basalt"
	}
	if s.set.Engine.BaseURL == "" {
		s.set.Engine.BaseURL = DefaultBaseURL
	}
	if s.set.Collection.EngineIntervalMS <= 0 {
		s.set.Collection.EngineIntervalMS = DefaultEngineIntervalMS
	}
	if s.set.Collection.HardwareIntervalMS <= 0 {
		s.set.Collection.HardwareIntervalMS = DefaultHardwareIntervalMS
	}
	if s.set.Collection.SlotsIntervalMS <= 0 {
		s.set.Collection.SlotsIntervalMS = DefaultSlotsIntervalMS
	}
	if s.set.Collection.RequestRetentionDays <= 0 {
		s.set.Collection.RequestRetentionDays = DefaultRequestRetention
	}
	if s.set.Collection.HistoryRetentionDays <= 0 {
		s.set.Collection.HistoryRetentionDays = DefaultHistoryRetention
	}
	if s.set.Network.Port <= 0 {
		s.set.Network.Port = DefaultPort
	}
	if s.set.Network.BindAddress == "" {
		s.set.Network.BindAddress = DefaultBindAddress
	}
	if s.set.Appearance.Theme == "" {
		s.set.Appearance.Theme = "system"
	}
	if s.set.About.Name == "" {
		s.set.About.Name = AppName
	}
	// 版本随二进制走(统一来源),旧配置里的 0.1.0 等值在加载时被覆盖。
	s.set.About.Version = Version
}

// Get returns the current settings (masked API key). The network fields
// (interfaces/addresses/URLs) are the snapshot computed by the last Load or
// ApplyPatch — NOT recomputed here, because enumerating OS adapters is a slow
// syscall and Get() is called from hot paths (per-request handlers, the
// collector's interval provider). Callers that must show live network state
// (the settings endpoint) use GetWithNetwork.
func (s *Store) Get() model.Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.masked()
}

// GetWithNetwork returns the current settings with the network fields
// (interfaces/addresses/URLs) recomputed live. Only the settings endpoint
// needs this; every other caller uses the cheap Get().
func (s *Store) GetWithNetwork() model.Settings {
	s.mu.RLock()
	out := s.masked()
	key := s.apiKey // copy under the lock: applyPatchExLocked writes s.apiKey
	s.mu.RUnlock()  // unlocked, and a lock-free read here raced the PUT path
	RefreshNetwork(&out, key)
	return out
}

// APIKey returns the raw API key ("" when unset). Internal use only — never
// serialize this into an HTTP response.
func (s *Store) APIKey() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.apiKey
}

// CollectionIntervals returns the engine/hardware collection intervals without
// the expense of a full network refresh. Get() recomputes local_urls /
// lan_urls / interfaces / addresses via RefreshNetwork (which enumerates OS
// adapters — a slow syscall on Windows), so it must not be called from a hot
// loop. The collector's interval provider runs under the collector mutex on
// every poll tick and only needs these two ints; this read keeps that path
// lock-and-return. Settings hot-updates still apply: a PUT rewrites s.set, and
// this reads it under the same RLock.
func (s *Store) CollectionIntervals() (engineMS, hwMS int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.set.Collection.EngineIntervalMS, s.set.Collection.HardwareIntervalMS
}

// DemoMode reports whether the app runs on demo data — a cheap read (no network
// refresh) for hot callers such as the SSE snapshot callback.
func (s *Store) DemoMode() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.set.DemoMode
}

// CloseToTray reports whether closing the window should minimize to the tray —
// a cheap read (no network refresh) for the window-close hook.
func (s *Store) CloseToTray() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.set.Desktop.CloseToTray
}

// StartMinimizedToTray reports whether the app should start minimized to the
// tray — a cheap read (no network refresh) for the startup hook.
func (s *Store) StartMinimizedToTray() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.set.Desktop.StartMinimized
}

// trimUTF8BOM 去掉 UTF-8 BOM(PowerShell 5.1 的 Set-Content -Encoding UTF8
// 等工具存盘会带上;Go 自己写的文件没有)。与 windowstate.go 的同名实现
// 一致(跨包不可复用:app 导入 config,方向相反)。
func trimUTF8BOM(b []byte) []byte {
	if len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		return b[3:]
	}
	return b
}

// desktopFillMissing 按磁盘原始 JSON 的键存在性补齐 desktop 块的缺失字段,
// 返回是否发生了补齐(需要写回)。close_to_tray 默认 true,而 json.Unmarshal
// 的 bool 零值是 false,不能靠零值补默认;desktop 整块缺失 → 两字段都取默认,
// 块在但个别键缺失 → 只补缺失键。raw 无法解析或 desktop 非对象时返回 false
// (结构体级 Unmarshal 已先行报错,此处不可达)。
func desktopFillMissing(set *model.Settings, data []byte) bool {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return false
	}
	blockRaw, hasBlock := raw["desktop"]
	if !hasBlock {
		set.Desktop = model.DesktopConfig{CloseToTray: true, StartMinimized: false}
		return true
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(blockRaw, &fields); err != nil {
		return false
	}
	filled := false
	if _, ok := fields["close_to_tray"]; !ok {
		set.Desktop.CloseToTray = true
		filled = true
	}
	if _, ok := fields["start_minimized"]; !ok {
		set.Desktop.StartMinimized = false
		filled = true
	}
	return filled
}

// Dir returns the data directory.
func (s *Store) Dir() string { return s.dir }

// masked returns settings with the key fields masked for API responses.
func (s *Store) masked() model.Settings {
	out := s.set
	out.Engine.APIKeySet = s.apiKey != ""
	out.Engine.APIKeyMasked = MaskAPIKey(s.apiKey)
	return out
}

// writeLocked persists the current settings + key. Caller holds s.mu (write).
func (s *Store) writeLocked() error {
	p := persisted{Settings: s.set, APIKey: s.apiKey}
	// Never persist computed network fields; they are refreshed on load.
	p.Network.LocalURLs = nil
	p.Network.LanURLs = nil
	p.Network.Interfaces = nil
	p.Network.Addresses = nil
	p.Network.Recommended = nil
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化配置失败: %w", err)
	}
	if err := os.WriteFile(s.path, data, 0o644); err != nil { //nolint:gosec // config may contain an API key; 0600 below
		return fmt.Errorf("写入配置文件失败: %w", err)
	}
	_ = os.Chmod(s.path, 0o600)
	return nil
}

// PatchEffect classifies how a validated settings patch takes effect at
// runtime (settings hot-update). The HTTP layer acts on the effect instead
// of guessing from patch pointers:
//
//   - RListen: the effective listen address (port/bind) changed → the HTTP
//     server should re-listen on ListenAddr (hot; no restart needed).
//   - Rebuild: the active collector's inputs actually changed → rebuild the
//     collector (a data-source switch; engine base URL / API key / slots
//     interval, which the basalt collector binds at build time). Same-value
//     patches never trigger a rebuild.
//   - RestartRequired: a change that cannot take effect at runtime. Currently
//     none — every setting is hot-updatable; RestartFields names the offenders
//     should that ever change.
//
// Everything else is hot by construction: the collector hub re-reads the
// intervals every loop, the prune loop re-reads retention every cycle, the
// LAN toggle and theme are presentation-only, and SSE pushes the new
// settings to every client.
type PatchEffect struct {
	RListen         bool
	ListenAddr      string
	Rebuild         bool
	RestartRequired bool
	RestartFields   []string
	// NetEnum: the network-affecting inputs (bind / lan_enabled / port)
	// actually changed, so ApplyPatchEx must re-run the OS adapter
	// enumeration. A patch that leaves all three at their previous values
	// (theme / interval / demo / key edits, or a same-value network patch)
	// reuses the last enumeration instead of paying ~1.4s of
	// GetAdaptersAddresses syscalls again — the computed URLs still reflect
	// the current port/bind/lan because they are derived from these very
	// inputs, which did not change.
	NetEnum bool
}

// ApplyPatchEx validates and persists a settings patch (contract §1
// PUT /api/v1/settings) and reports how the change takes effect. It is the
// full-fidelity twin of ApplyPatch — same validation, persistence and
// network refresh — plus the PatchEffect classification for the hot-reload
// coordinator (internal/server putSettings → Server.Relisten / reload).
//
// OS-adapter enumeration (RefreshNetwork, ~700ms cold on Windows) must NEVER
// run under the store lock — it would stall every Get()/CollectionIntervals/
// DemoMode reader for its duration. The work is split: (1) locked
// validate+mutate+persist, (2) unlocked enumeration on a private copy,
// (3) short locked write-back of the computed fields into the in-memory
// snapshot (which is never persisted — see writeLocked).
func (s *Store) ApplyPatchEx(p model.SettingsPatch) (model.Settings, PatchEffect, error) {
	_, eff, err := s.applyPatchExLocked(p)
	if err != nil {
		return model.Settings{}, PatchEffect{}, err
	}
	// Re-enumerate OS adapters ONLY when a network input actually changed.
	// Otherwise the in-memory block (from Load / the last network-affecting
	// patch) is still valid for the unchanged port/bind/lan, and re-running
	// ~1.4s of GetAdaptersAddresses syscalls per patch is pure waste — rapid
	// settings edits hammer this path. The returned snapshot still carries the
	// correct URLs because they are derived from the very inputs that did not
	// change.
	if !eff.NetEnum {
		s.mu.RLock()
		out := s.masked()
		s.mu.RUnlock()
		return out, eff, nil
	}
	// (2) Unlocked enumeration: copy out, release, enumerate.
	s.mu.RLock()
	out := s.masked()
	key := s.apiKey
	s.mu.RUnlock()
	RefreshNetwork(&out, key)
	// (3) Write the computed fields back under a short lock (no I/O here).
	s.mu.Lock()
	s.set.Network = out.Network
	s.mu.Unlock()
	return out, eff, nil
}

// ApplyPatch validates and persists a settings patch (contract §1
// PUT /api/v1/settings). It returns the updated settings (masked) and
// whether a restart is required. Deprecated in favour of ApplyPatchEx, which
// additionally classifies hot-reload effects; the restart flag here keeps the
// historical semantics: RestartRequired || RListen (a listen-address change
// used to require a restart before hot re-listen existed).
func (s *Store) ApplyPatch(p model.SettingsPatch) (model.Settings, bool, error) {
	out, eff, err := s.ApplyPatchEx(p)
	if err != nil {
		return model.Settings{}, false, err
	}
	return out, eff.RestartRequired || eff.RListen, nil
}

// applyPatchExLocked is the locked half of ApplyPatchEx: validation,
// mutation, effect classification, persistence. On any validation or
// persistence error the store is left untouched — the settings snapshot AND
// the API key are worked on as copies and committed together, so a patch
// carrying a valid key change and an invalid field leaves neither applied.
func (s *Store) applyPatchExLocked(p model.SettingsPatch) (model.Settings, PatchEffect, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Work on copies; only commit on success.
	next := s.set
	nextKey := s.apiKey
	eff := PatchEffect{}

	// Snapshot the previous effective values for STRICT classification:
	// a patch that re-sends an unchanged value must not trigger RListen or
	// a collector rebuild.
	oldDemo := next.DemoMode
	oldBaseURL := next.Engine.BaseURL
	oldKey := s.apiKey
	oldSlots := next.Collection.SlotsIntervalMS
	oldPort := next.Network.Port
	oldBind := next.Network.BindAddress
	oldLAN := next.Network.LANEnabled

	if p.DemoMode != nil {
		next.DemoMode = *p.DemoMode
	}
	if p.Engine != nil {
		if p.Engine.BaseURL != nil {
			if err := ValidateBaseURL(*p.Engine.BaseURL); err != nil {
				return model.Settings{}, PatchEffect{}, &ValidationError{Field: "engine.base_url", Message: err.Error()}
			}
			next.Engine.BaseURL = *p.Engine.BaseURL
		}
		if p.Engine.APIKey != nil {
			nextKey = *p.Engine.APIKey // "" clears
		}
	}
	if p.Collection != nil {
		if p.Collection.EngineIntervalMS != nil {
			if err := validateInterval("collection.engine_interval_ms", *p.Collection.EngineIntervalMS); err != nil {
				return model.Settings{}, PatchEffect{}, err
			}
			next.Collection.EngineIntervalMS = *p.Collection.EngineIntervalMS
		}
		if p.Collection.HardwareIntervalMS != nil {
			if err := validateInterval("collection.hardware_interval_ms", *p.Collection.HardwareIntervalMS); err != nil {
				return model.Settings{}, PatchEffect{}, err
			}
			next.Collection.HardwareIntervalMS = *p.Collection.HardwareIntervalMS
		}
		if p.Collection.SlotsIntervalMS != nil {
			if err := validateInterval("collection.slots_interval_ms", *p.Collection.SlotsIntervalMS); err != nil {
				return model.Settings{}, PatchEffect{}, err
			}
			next.Collection.SlotsIntervalMS = *p.Collection.SlotsIntervalMS
		}
		if p.Collection.RequestRetentionDays != nil {
			if err := validateRetention("collection.request_retention_days", *p.Collection.RequestRetentionDays); err != nil {
				return model.Settings{}, PatchEffect{}, err
			}
			next.Collection.RequestRetentionDays = *p.Collection.RequestRetentionDays
		}
		if p.Collection.HistoryRetentionDays != nil {
			if err := validateRetention("collection.history_retention_days", *p.Collection.HistoryRetentionDays); err != nil {
				return model.Settings{}, PatchEffect{}, err
			}
			next.Collection.HistoryRetentionDays = *p.Collection.HistoryRetentionDays
		}
	}
	if p.Network != nil {
		if p.Network.LANEnabled != nil {
			next.Network.LANEnabled = *p.Network.LANEnabled
		}
		if p.Network.Port != nil {
			if err := validatePort("network.port", *p.Network.Port); err != nil {
				return model.Settings{}, PatchEffect{}, err
			}
			next.Network.Port = *p.Network.Port
		}
		if p.Network.BindAddress != nil {
			if err := ValidateBindAddress(*p.Network.BindAddress); err != nil {
				return model.Settings{}, PatchEffect{}, &ValidationError{Field: "network.bind_address", Message: err.Error()}
			}
			next.Network.BindAddress = *p.Network.BindAddress
		}
	}
	if p.Appearance != nil {
		if p.Appearance.Theme != nil {
			if err := ValidateTheme(*p.Appearance.Theme); err != nil {
				return model.Settings{}, PatchEffect{}, &ValidationError{Field: "appearance.theme", Message: err.Error()}
			}
			next.Appearance.Theme = *p.Appearance.Theme
		}
	}
	if p.Desktop != nil {
		// 桌面行为两个开关均为布尔,无取值范围校验;nil 字段保持不变。
		if p.Desktop.CloseToTray != nil {
			next.Desktop.CloseToTray = *p.Desktop.CloseToTray
		}
		if p.Desktop.StartMinimized != nil {
			next.Desktop.StartMinimized = *p.Desktop.StartMinimized
		}
	}

	// ---- Effect classification (post-mutation, pre-commit) ----
	if next.Network.Port != oldPort || next.Network.BindAddress != oldBind {
		eff.RListen = true
		eff.ListenAddr = net.JoinHostPort(next.Network.BindAddress, strconv.Itoa(next.Network.Port))
	}
	// Network re-enumeration is needed only when an input to the address/URL
	// computation changed. Strict like RListen/Rebuild: a same-value network
	// patch must NOT re-enumerate.
	if next.Network.Port != oldPort || next.Network.BindAddress != oldBind || next.Network.LANEnabled != oldLAN {
		eff.NetEnum = true
	}
	newDemo := oldDemo
	if p.DemoMode != nil {
		newDemo = *p.DemoMode
	}
	if newDemo != oldDemo {
		eff.Rebuild = true // demo↔real swaps the mock/basalt collector
	} else if !newDemo {
		// Real mode only: the basalt collector binds these at build time,
		// so a real change needs a rebuild. Demo mode ignores them (the mock
		// collector never reads engine settings); a later switch to real
		// picks the current values up via the demo-change rebuild.
		if p.Engine != nil && p.Engine.BaseURL != nil && *p.Engine.BaseURL != oldBaseURL {
			eff.Rebuild = true
		}
		if p.Engine != nil && p.Engine.APIKey != nil && nextKey != oldKey {
			eff.Rebuild = true
		}
		if p.Collection != nil && p.Collection.SlotsIntervalMS != nil && *p.Collection.SlotsIntervalMS != oldSlots {
			eff.Rebuild = true
		}
	}

	// ---- Commit (settings + key atomically; roll back on persist failure) ----
	oldSet := s.set
	s.set = next
	s.apiKey = nextKey
	s.set.About.DataDir = s.dir
	if err := s.writeLocked(); err != nil {
		s.set = oldSet
		s.apiKey = oldKey
		return model.Settings{}, PatchEffect{}, err
	}
	return s.set, eff, nil
}

// ValidateBaseURL checks an http(s) URL.
func ValidateBaseURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return fmt.Errorf("必须是合法的 URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("URL 协议必须是 http 或 https")
	}
	return nil
}

// ValidateBindAddress checks a listen address: 0.0.0.0, a concrete IP, etc.
func ValidateBindAddress(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fmt.Errorf("监听地址不能为空")
	}
	if ip := net.ParseIP(raw); ip == nil {
		return fmt.Errorf("必须是合法 IP 地址(如 0.0.0.0 或 127.0.0.1)")
	}
	return nil
}

// ValidateTheme checks the theme enum.
func ValidateTheme(theme string) error {
	switch theme {
	case "light", "dark", "system":
		return nil
	}
	return fmt.Errorf("必须是 light、dark 或 system")
}

func validatePort(field string, v int) error {
	if v < 1024 || v > 65535 {
		return &ValidationError{Field: field, Message: "端口必须在 1024-65535 之间"}
	}
	return nil
}

func validateInterval(field string, v int) error {
	if v < 250 || v > 60000 {
		return &ValidationError{Field: field, Message: "采集间隔必须在 250-60000 毫秒之间"}
	}
	return nil
}

func validateRetention(field string, v int) error {
	if v < 1 || v > 3650 {
		return &ValidationError{Field: field, Message: "保留天数必须在 1-3650 之间"}
	}
	return nil
}

// MaskAPIKey masks an API key for display: keep an "sk-" prefix when present
// plus the last 4 characters ("sk-***1234"); "" stays "".
func MaskAPIKey(key string) string {
	if key == "" {
		return ""
	}
	if len(key) <= 4 {
		return "***"
	}
	tail := key[len(key)-4:]
	if strings.HasPrefix(key, "sk-") && len(key) > 7 {
		return "sk-***" + tail
	}
	return "***" + tail
}

// virtualKeywords mark virtual adapters (contract: exclude from LAN URLs).
// Matched case-insensitively against the interface name.
var virtualKeywords = []string{
	"tap", "vethernet", "hamachi", "zerotier", "wireguard", "tailscale",
	"loopback", "pseudo", "ppp", "tunnel",
}

// vpnKeywords mark VPN/tunnel adapters specifically: classified separately
// from generic virtual adapters. Checked before virtualKeywords.
var vpnKeywords = []string{
	"wireguard", "tailscale", "zerotier", "hamachi", "ppp", "tunnel", "vpn",
}

// Address kind constants (network address classification).
const (
	KindLoopback = "loopback" // 本机(127.x / ::1)
	KindLANIPv4  = "lan_ipv4" // 局域网 IPv4(物理网卡)
	KindIPv6     = "ipv6"
	KindVirtual  = "virtual" // 虚拟网卡(WSL/Hyper-V/TAP 等)
	KindVPN      = "vpn"     // VPN/隧道适配器
)

// IsVirtualName reports whether an interface name looks virtual.
func IsVirtualName(name string) bool {
	n := strings.ToLower(name)
	for _, kw := range virtualKeywords {
		if strings.Contains(n, kw) {
			return true
		}
	}
	return false
}

// ClassifyKind classifies one interface address. name is the interface name,
// ip the address. Loopback wins; then VPN keywords; then generic virtual;
// remaining IPv4 is a LAN candidate, everything else IPv6.
func ClassifyKind(name string, ip net.IP) string {
	if ip.IsLoopback() {
		return KindLoopback
	}
	n := strings.ToLower(name)
	for _, kw := range vpnKeywords {
		if strings.Contains(n, kw) {
			return KindVPN
		}
	}
	if IsVirtualName(name) {
		return KindVirtual
	}
	if ip.To4() != nil {
		return KindLANIPv4
	}
	return KindIPv6
}

// URLForIP builds the http access URL for an address. IPv6 hosts are
// bracketed via net.JoinHostPort (http://[addr]:port).
func URLForIP(ip net.IP, port int) string {
	return "http://" + net.JoinHostPort(ip.String(), strconv.Itoa(port))
}

// BindSupportsFamily reports whether the configured bind address can serve
// the address family of ip:
//   - "" or "0.0.0.0" → IPv4 only (wildcard v4)
//   - "::"            → IPv6 only (wildcard v6)
//   - a concrete IP   → its own family only
//
// Anything unparsable → false (no links offered).
func BindSupportsFamily(bind string, ip net.IP) bool {
	bind = strings.TrimSpace(bind)
	switch bind {
	case "", "0.0.0.0":
		return ip.To4() != nil
	case "::":
		return ip.To4() == nil
	}
	b := net.ParseIP(bind)
	if b == nil || ip == nil {
		return false
	}
	return (b.To4() != nil) == (ip.To4() != nil)
}

// EnumInterfaces lists IPv4/IPv6 unicast addresses of all interfaces,
// marking virtual adapters. Link-local addresses are skipped.
func EnumInterfaces() []model.NetIface {
	ifaces, err := net.Interfaces()
	if err != nil {
		return []model.NetIface{}
	}
	out := make([]model.NetIface, 0, len(ifaces))
	for _, ifi := range ifaces {
		virtual := ifi.Flags&net.FlagLoopback != 0 || IsVirtualName(ifi.Name)
		addrs, err := ifi.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLoopback() {
				continue
			}
			out = append(out, model.NetIface{
				Name:    ifi.Name,
				Address: ip.String(),
				Virtual: virtual,
			})
		}
	}
	return out
}

// EnumNetAddresses enumerates every non-link-local unicast address of every
// interface as a structured NetAddress. URLs are generated only when the
// configured bind supports the address family AND (the address is loopback
// OR lanEnabled) — otherwise URL stays "" (address shown without a link).
// Loopback addresses are included (kind loopback, 本机).
func EnumNetAddresses(bind string, lanEnabled bool, port int) []model.NetAddress {
	if port <= 0 {
		port = DefaultPort
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return []model.NetAddress{}
	}
	out := make([]model.NetAddress, 0, len(ifaces))
	for _, ifi := range ifaces {
		virtual := ifi.Flags&net.FlagLoopback != 0 || IsVirtualName(ifi.Name)
		addrs, err := ifi.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil || ip.IsUnspecified() || ip.IsLinkLocalUnicast() {
				continue
			}
			kind := ClassifyKind(ifi.Name, ip)
			entry := model.NetAddress{
				Kind:    kind,
				Address: ip.String(),
				Label:   ifi.Name,
				Iface:   ifi.Name,
				Virtual: virtual,
			}
			// Links only for loopback and physical-family addresses; virtual
			// adapters and VPN must never be marked accessible indiscriminately
			// (settings page network classification). Family support is checked
			// before any URL.
			linkable := kind == KindLoopback || ((kind == KindLANIPv4 || kind == KindIPv6) && lanEnabled)
			if linkable && BindSupportsFamily(bind, ip) {
				entry.URL = URLForIP(ip, port)
			}
			out = append(out, entry)
		}
	}
	return out
}

// defaultRouteIP probes the OS default route by "connecting" a UDP socket to
// a public address (no packet is sent) and reading the local source address —
// the interface the OS would use for outbound traffic. Returns "" on failure.
func defaultRouteIP() string {
	conn, err := net.DialTimeout("udp", "8.8.8.8:80", 500*time.Millisecond)
	if err != nil {
		return ""
	}
	defer conn.Close()
	if addr, ok := conn.LocalAddr().(*net.UDPAddr); ok {
		return addr.IP.String()
	}
	return ""
}

// PickRecommended selects the recommended LAN IPv4 access entry from the
// enumerated addresses: prefer the entry matching the OS default-route source
// IP, otherwise the first LAN IPv4 entry. Returns nil when no LAN IPv4
// candidate with a usable URL exists (LAN disabled / family unsupported).
func PickRecommended(addrs []model.NetAddress, routeIP string) *model.NetAddress {
	var first *model.NetAddress
	for i := range addrs {
		a := &addrs[i]
		if a.Kind != KindLANIPv4 || a.URL == "" {
			continue
		}
		if routeIP != "" && a.Address == routeIP {
			return a
		}
		if first == nil {
			first = a
		}
	}
	return first
}

// RefreshNetwork recomputes local_urls / lan_urls / interfaces / addresses /
// recommended for s. bindHint is the currently configured bind address.
func RefreshNetwork(s *model.Settings, _ string) {
	ifaces := EnumInterfaces()
	s.Network.Interfaces = ifaces

	port := s.Network.Port
	if port <= 0 {
		port = DefaultPort
	}
	bind := s.Network.BindAddress
	if bind == "" {
		bind = DefaultBindAddress
	}

	// Structured addresses — source of truth for the UI.
	s.Network.Addresses = EnumNetAddresses(bind, s.Network.LANEnabled, port)
	s.Network.Recommended = nil
	if s.Network.LANEnabled {
		s.Network.Recommended = PickRecommended(s.Network.Addresses, defaultRouteIP())
	}

	// Legacy flat URL lists (kept for contract compatibility).
	s.Network.LocalURLs = []string{fmt.Sprintf("http://127.0.0.1:%d", port)}
	if ip := net.ParseIP(bind); ip != nil && !ip.IsUnspecified() && !ip.IsLoopback() {
		s.Network.LocalURLs = append(s.Network.LocalURLs, URLForIP(ip, port))
	}

	s.Network.LanURLs = nil
	if s.Network.LANEnabled {
		seen := map[string]bool{}
		for _, a := range s.Network.Addresses {
			if a.Kind != KindLANIPv4 || a.URL == "" || seen[a.Address] {
				continue
			}
			seen[a.Address] = true
			s.Network.LanURLs = append(s.Network.LanURLs, a.URL)
		}
	}
}
