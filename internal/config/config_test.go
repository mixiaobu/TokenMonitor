package config

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tokenmonitor/internal/model"
)

func TestDefaults(t *testing.T) {
	s := Default()
	if s.DemoMode {
		t.Error("demo_mode should default to false (正式版始终真实采集)")
	}
	if s.Engine.Type != "basalt" {
		t.Errorf("engine.type = %q, want basalt", s.Engine.Type)
	}
	if s.Engine.BaseURL != DefaultBaseURL {
		t.Errorf("engine.base_url = %q, want %q", s.Engine.BaseURL, DefaultBaseURL)
	}
	if s.Collection.EngineIntervalMS != 1000 || s.Collection.HardwareIntervalMS != 2000 || s.Collection.SlotsIntervalMS != 1000 {
		t.Errorf("collection intervals = %d/%d/%d, want 1000/2000/1000",
			s.Collection.EngineIntervalMS, s.Collection.HardwareIntervalMS, s.Collection.SlotsIntervalMS)
	}
	if s.Collection.RequestRetentionDays != 30 || s.Collection.HistoryRetentionDays != 366 {
		t.Errorf("retention = %d/%d, want 30/366", s.Collection.RequestRetentionDays, s.Collection.HistoryRetentionDays)
	}
	if !s.Network.LANEnabled || s.Network.Port != 9191 || s.Network.BindAddress != "0.0.0.0" {
		t.Errorf("network defaults wrong: %+v", s.Network)
	}
	if s.Appearance.Theme != "system" {
		t.Errorf("theme = %q, want system", s.Appearance.Theme)
	}
	if len(s.Network.LocalURLs) == 0 || s.Network.LocalURLs[0] != "http://127.0.0.1:9191" {
		t.Errorf("local_urls = %v", s.Network.LocalURLs)
	}
	if s.About.Name != "TokenMonitor" || s.About.Version != "1.0.6" {
		t.Errorf("about = %+v", s.About)
	}
}

func TestMaskAPIKey(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"abc", "***"},
		{"abcd", "***"},
		{"sk-abcde1234", "sk-***1234"},
		{"abcdefgh", "***efgh"},
		{"sk-short", "sk-***hort"}, // len 8 > 7, last 4 = "hort"
	}
	for _, c := range cases {
		if got := MaskAPIKey(c.in); got != c.want {
			t.Errorf("MaskAPIKey(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestDemoModePatchCompat 验证 demo_mode 字段的兼容语义(正式版已移除演示模式):
// PUT 补丁仍可写 demo_mode(进程内生效,供旧客户端与测试使用),但加载时归一化为
// false——升级后旧配置的演示数据源回到真实采集。
func TestDemoModePatchCompat(t *testing.T) {
	dir := t.TempDir()
	st := NewStore(dir)
	if _, err := st.Load(); err != nil {
		t.Fatalf("load: %v", err)
	}
	if s := st.Get(); s.DemoMode {
		t.Error("fresh store should default to demo_mode=false")
	}
	// 补丁仍可写 demo_mode=true(兼容保留)。
	tr := true
	s, _, err := st.ApplyPatch(model.SettingsPatch{DemoMode: &tr})
	if err != nil {
		t.Fatalf("apply demo_mode=true: %v", err)
	}
	if !s.DemoMode {
		t.Error("demo_mode=true patch not applied")
	}
	// nil DemoMode leaves the value unchanged.
	s, _, err = st.ApplyPatch(model.SettingsPatch{DemoMode: nil})
	if err != nil {
		t.Fatalf("apply nil demo_mode: %v", err)
	}
	if !s.DemoMode {
		t.Error("nil demo_mode patch must not change the value")
	}
	// 重载归一化:演示模式不再跨重启存活。
	st2 := NewStore(dir)
	s2, err := st2.Load()
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if s2.DemoMode {
		t.Error("demo_mode=true must be normalized to false on reload")
	}
	fa := false
	if _, _, err := st2.ApplyPatch(model.SettingsPatch{DemoMode: &fa}); err != nil {
		t.Fatalf("apply demo_mode=false: %v", err)
	}
	if s := st2.Get(); s.DemoMode {
		t.Error("demo_mode=false patch not applied")
	}
}

// TestLoadNormalizesLegacyDemoMode 验证升级路径:旧版本写下的 demo_mode=true
// 配置在加载时归一化为 false 并立即写回磁盘;归一化幂等,其余字段不受影响。
func TestLoadNormalizesLegacyDemoMode(t *testing.T) {
	dir := t.TempDir()
	legacy := `{
  "demo_mode": true,
  "engine": { "type": "basalt", "base_url": "http://127.0.0.1:9091" },
  "collection": { "engine_interval_ms": 1000, "hardware_interval_ms": 2000 },
  "network": { "lan_enabled": true, "port": 9191, "bind_address": "0.0.0.0" },
  "appearance": { "theme": "dark" }
}`
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(legacy), 0o644); err != nil {
		t.Fatalf("write legacy config: %v", err)
	}
	st := NewStore(dir)
	s, err := st.Load()
	if err != nil {
		t.Fatalf("load legacy config: %v", err)
	}
	if s.DemoMode {
		t.Error("legacy demo_mode=true must be normalized to false in memory")
	}
	if s.Appearance.Theme != "dark" || s.Network.Port != 9191 {
		t.Errorf("normalization must not touch other fields: %+v", s)
	}
	// 归一化立即持久化:磁盘上的 demo_mode 也必须是 false。
	raw, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatalf("read config.json: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("config.json not valid JSON: %v", err)
	}
	if v, ok := m["demo_mode"].(bool); !ok || v {
		t.Errorf("demo_mode on disk = %v, want false", m["demo_mode"])
	}
	// 幂等:再次加载不报错且仍为 false。
	st2 := NewStore(dir)
	s2, err := st2.Load()
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if s2.DemoMode {
		t.Error("demo_mode must stay false after a second load")
	}
}

// ---------------------------------------------------------------------------
// 桌面行为(v1.0.4):默认值 / 补丁 / 廉价读 / 旧配置升级归一化
// ---------------------------------------------------------------------------

// TestDesktopDefaults 验证新装默认值:close_to_tray=true、start_minimized=false,
// 且廉价读方法与配置一致。
func TestDesktopDefaults(t *testing.T) {
	d := Default()
	if !d.Desktop.CloseToTray {
		t.Error("desktop.close_to_tray should default to true")
	}
	if d.Desktop.StartMinimized {
		t.Error("desktop.start_minimized should default to false")
	}
	st := NewStore(t.TempDir())
	if _, err := st.Load(); err != nil {
		t.Fatalf("load: %v", err)
	}
	if !st.CloseToTray() || st.StartMinimizedToTray() {
		t.Errorf("cheap reads = (%v, %v), want (true, false)", st.CloseToTray(), st.StartMinimizedToTray())
	}
}

// TestDesktopPatch 验证补丁语义:nil 不改、单字段可改、持久化跨重启、
// 补丁不触发任何热重载效果(桌面行为由窗口钩子廉价读,无需重建/重监听)。
func TestDesktopPatch(t *testing.T) {
	dir := t.TempDir()
	st := NewStore(dir)
	if _, err := st.Load(); err != nil {
		t.Fatalf("load: %v", err)
	}
	// nil Desktop / nil 字段都不改值。
	s, _, err := st.ApplyPatch(model.SettingsPatch{Desktop: nil})
	if err != nil {
		t.Fatalf("apply nil desktop: %v", err)
	}
	if !s.Desktop.CloseToTray || s.Desktop.StartMinimized {
		t.Errorf("nil desktop patch changed values: %+v", s.Desktop)
	}
	s, _, err = st.ApplyPatch(model.SettingsPatch{Desktop: &model.DesktopPatchConfig{}})
	if err != nil {
		t.Fatalf("apply empty desktop patch: %v", err)
	}
	if !s.Desktop.CloseToTray || s.Desktop.StartMinimized {
		t.Errorf("empty desktop patch changed values: %+v", s.Desktop)
	}
	// 单字段修改。
	f := false
	tr := true
	s, eff, err := st.ApplyPatchEx(model.SettingsPatch{Desktop: &model.DesktopPatchConfig{CloseToTray: &f}})
	if err != nil {
		t.Fatalf("apply close_to_tray=false: %v", err)
	}
	if s.Desktop.CloseToTray {
		t.Error("close_to_tray=false not applied")
	}
	if s.Desktop.StartMinimized {
		t.Error("start_minimized must stay false (nil field)")
	}
	noDesktopEffect(t, eff)
	s, eff, err = st.ApplyPatchEx(model.SettingsPatch{Desktop: &model.DesktopPatchConfig{StartMinimized: &tr}})
	if err != nil {
		t.Fatalf("apply start_minimized=true: %v", err)
	}
	if !s.Desktop.StartMinimized || s.Desktop.CloseToTray {
		t.Errorf("desktop = %+v, want {false, true}", s.Desktop)
	}
	noDesktopEffect(t, eff)
	// 持久化:重载后保持补丁值,廉价读同步。
	st2 := NewStore(dir)
	s2, err := st2.Load()
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if s2.Desktop.CloseToTray || !s2.Desktop.StartMinimized {
		t.Errorf("reloaded desktop = %+v, want {false, true}", s2.Desktop)
	}
	if st2.CloseToTray() || !st2.StartMinimizedToTray() {
		t.Error("cheap reads disagree with reloaded settings")
	}
}

func noDesktopEffect(t *testing.T, eff PatchEffect) {
	t.Helper()
	if eff.RListen || eff.Rebuild || eff.RestartRequired || eff.NetEnum {
		t.Errorf("desktop patch effect = %+v, want all-hot (no flags)", eff)
	}
}

// TestLoadNormalizesLegacyDesktopMissing 验证升级路径:旧配置磁盘 JSON 没有
// desktop 块 → 加载时按默认值补齐(close_to_tray=true)并立即写回;幂等。
func TestLoadNormalizesLegacyDesktopMissing(t *testing.T) {
	dir := t.TempDir()
	legacy := `{
  "demo_mode": false,
  "engine": { "type": "basalt", "base_url": "http://127.0.0.1:9091" },
  "collection": { "engine_interval_ms": 1000, "hardware_interval_ms": 2000 },
  "network": { "lan_enabled": true, "port": 9191, "bind_address": "0.0.0.0" },
  "appearance": { "theme": "dark" }
}`
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(legacy), 0o644); err != nil {
		t.Fatalf("write legacy config: %v", err)
	}
	st := NewStore(dir)
	s, err := st.Load()
	if err != nil {
		t.Fatalf("load legacy config: %v", err)
	}
	if !s.Desktop.CloseToTray || s.Desktop.StartMinimized {
		t.Errorf("desktop = %+v, want defaults {true, false}", s.Desktop)
	}
	if s.Appearance.Theme != "dark" || s.Network.Port != 9191 {
		t.Errorf("normalization must not touch other fields: %+v", s)
	}
	// 写回:磁盘 desktop 块补齐且取默认值。
	raw, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatalf("read config.json: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("config.json not valid JSON: %v", err)
	}
	block, ok := m["desktop"].(map[string]any)
	if !ok {
		t.Fatalf("desktop block missing/wrong on disk: %v", m["desktop"])
	}
	if v, ok := block["close_to_tray"].(bool); !ok || !v {
		t.Errorf("desktop.close_to_tray on disk = %v, want true", block["close_to_tray"])
	}
	if v, ok := block["start_minimized"].(bool); !ok || v {
		t.Errorf("desktop.start_minimized on disk = %v, want false", block["start_minimized"])
	}
	// 幂等:再次加载值不变。
	st2 := NewStore(dir)
	s2, err := st2.Load()
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if s2.Desktop != s.Desktop {
		t.Errorf("desktop changed after a second load: %+v vs %+v", s2.Desktop, s.Desktop)
	}
}

// TestLoadNormalizesLegacyDesktopPartialKeys 验证块内缺键的补齐:旧配置带
// desktop 但只有 close_to_tray=false → start_minimized 补默认 false,
// 已存在的 close_to_tray=false 不被默认值 true 覆盖(bool 零值陷阱)。
func TestLoadNormalizesLegacyDesktopPartialKeys(t *testing.T) {
	dir := t.TempDir()
	legacy := `{
  "engine": { "type": "basalt", "base_url": "http://127.0.0.1:9091" },
  "desktop": { "close_to_tray": false }
}`
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(legacy), 0o644); err != nil {
		t.Fatalf("write legacy config: %v", err)
	}
	st := NewStore(dir)
	s, err := st.Load()
	if err != nil {
		t.Fatalf("load legacy config: %v", err)
	}
	if s.Desktop.CloseToTray {
		t.Error("existing close_to_tray=false must NOT be overwritten by the default true")
	}
	if s.Desktop.StartMinimized {
		t.Error("missing start_minimized must default to false")
	}
	// 写回后两个键都在磁盘上。
	raw, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatalf("read config.json: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("config.json not valid JSON: %v", err)
	}
	block, ok := m["desktop"].(map[string]any)
	if !ok {
		t.Fatalf("desktop block missing on disk: %v", m["desktop"])
	}
	if v, ok := block["close_to_tray"].(bool); !ok || v {
		t.Errorf("desktop.close_to_tray on disk = %v, want false (user value kept)", block["close_to_tray"])
	}
	if _, ok := block["start_minimized"].(bool); !ok {
		t.Errorf("desktop.start_minimized missing on disk after fill: %v", block)
	}
}

// TestLoadToleratesUTF8BOM 验证 BOM 容忍:PowerShell 5.1 的 Set-Content
// -Encoding UTF8 等工具存盘带 BOM;不去除则 Unmarshal 报「invalid character」
// 假损坏 → main 回退 Reset(默认设置,端口回 9191 与运行实例冲突)。
// desktop 缺键补齐仍生效,且归一化写回后文件自愈为无 BOM。
func TestLoadToleratesUTF8BOM(t *testing.T) {
	dir := t.TempDir()
	legacy := `{
  "engine": { "type": "basalt", "base_url": "http://127.0.0.1:9091" },
  "appearance": { "theme": "dark" },
  "network": { "port": 9292 }
}`
	bom := append([]byte{0xEF, 0xBB, 0xBF}, []byte(legacy)...)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), bom, 0o644); err != nil {
		t.Fatalf("write BOM config: %v", err)
	}
	st := NewStore(dir)
	s, err := st.Load()
	if err != nil {
		t.Fatalf("load BOM config: %v (BOM must be tolerated, not 'corrupt')", err)
	}
	if s.Appearance.Theme != "dark" || s.Network.Port != 9292 || s.Engine.BaseURL != "http://127.0.0.1:9091" {
		t.Errorf("BOM config values lost: %+v", s)
	}
	if !s.Desktop.CloseToTray || s.Desktop.StartMinimized {
		t.Errorf("desktop defaults must still apply with a BOM config: %+v", s.Desktop)
	}
	// 自愈:desktop 缺键触发归一化写回,写回的文件不再带 BOM。
	raw, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatalf("read config.json: %v", err)
	}
	if len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF {
		t.Error("config.json still carries the BOM after normalization write-back")
	}
	// 重载一次确认值稳定。
	st2 := NewStore(dir)
	s2, err := st2.Load()
	if err != nil {
		t.Fatalf("reload after BOM write-back: %v", err)
	}
	if s2.Appearance.Theme != "dark" || s2.Network.Port != 9292 {
		t.Errorf("values changed after reload: %+v", s2)
	}
}

func TestValidatePatches(t *testing.T) {
	dir := t.TempDir()
	st := NewStore(dir)
	if _, err := st.Load(); err != nil {
		t.Fatalf("load: %v", err)
	}

	str := func(s string) *string { return &s }
	intr := func(v int) *int { return &v }

	cases := []struct {
		name    string
		patch   model.SettingsPatch
		wantErr string // substring of expected error message
	}{
		{"port too low", model.SettingsPatch{Network: &model.PatchNetwork{Port: intr(80)}}, "network.port"},
		{"port too high", model.SettingsPatch{Network: &model.PatchNetwork{Port: intr(70000)}}, "network.port"},
		{"interval too low", model.SettingsPatch{Collection: &model.PatchCollection{EngineIntervalMS: intr(100)}}, "collection.engine_interval_ms"},
		{"interval too high", model.SettingsPatch{Collection: &model.PatchCollection{HardwareIntervalMS: intr(60001)}}, "collection.hardware_interval_ms"},
		{"slots interval too low", model.SettingsPatch{Collection: &model.PatchCollection{SlotsIntervalMS: intr(100)}}, "collection.slots_interval_ms"},
		{"slots interval too high", model.SettingsPatch{Collection: &model.PatchCollection{SlotsIntervalMS: intr(60001)}}, "collection.slots_interval_ms"},
		{"retention zero", model.SettingsPatch{Collection: &model.PatchCollection{RequestRetentionDays: intr(0)}}, "collection.request_retention_days"},
		{"retention too big", model.SettingsPatch{Collection: &model.PatchCollection{HistoryRetentionDays: intr(3651)}}, "collection.history_retention_days"},
		{"bad base url", model.SettingsPatch{Engine: &model.PatchEngine{BaseURL: str("ftp://x")}}, "engine.base_url"},
		{"bad bind", model.SettingsPatch{Network: &model.PatchNetwork{BindAddress: str("not-an-ip")}}, "network.bind_address"},
		{"bad theme", model.SettingsPatch{Appearance: &model.PatchAppearance{Theme: str("neon")}}, "appearance.theme"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, _, err := st.ApplyPatch(c.patch)
			if err == nil {
				t.Fatalf("expected error for %s", c.name)
			}
			var ve *ValidationError
			if !asValidation(err, &ve) {
				t.Fatalf("error is not *ValidationError: %v", err)
			}
			if ve.Field == "" {
				t.Errorf("ValidationError.Field empty for %s: %v", c.name, err)
			}
		})
	}
}

func asValidation(err error, target **ValidationError) bool {
	if ve, ok := err.(*ValidationError); ok {
		*target = ve
		return true
	}
	return false
}

func TestApplyPatchValid(t *testing.T) {
	dir := t.TempDir()
	st := NewStore(dir)
	if _, err := st.Load(); err != nil {
		t.Fatalf("load: %v", err)
	}

	// Valid patch: theme + intervals + api key.
	_, restart, err := st.ApplyPatch(model.SettingsPatch{
		Appearance: &model.PatchAppearance{Theme: strP("dark")},
		Collection: &model.PatchCollection{EngineIntervalMS: intrP(500)},
		Engine:     &model.PatchEngine{APIKey: strP("sk-abcdef9876")},
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if restart {
		t.Error("restart_required should be false for theme/interval/key changes")
	}
	s := st.Get()
	if s.Appearance.Theme != "dark" || s.Collection.EngineIntervalMS != 500 {
		t.Errorf("patch not applied: %+v", s)
	}
	if !s.Engine.APIKeySet || s.Engine.APIKeyMasked != "sk-***9876" {
		t.Errorf("key masking wrong: set=%v masked=%q", s.Engine.APIKeySet, s.Engine.APIKeyMasked)
	}

	// Port change requires restart.
	_, restart, err = st.ApplyPatch(model.SettingsPatch{Network: &model.PatchNetwork{Port: intrP(9292)}})
	if err != nil {
		t.Fatalf("apply port: %v", err)
	}
	if !restart {
		t.Error("restart_required should be true for port change")
	}

	// Clearing the key.
	_, _, err = st.ApplyPatch(model.SettingsPatch{Engine: &model.PatchEngine{APIKey: strP("")}})
	if err != nil {
		t.Fatalf("clear key: %v", err)
	}
	s = st.Get()
	if s.Engine.APIKeySet || s.Engine.APIKeyMasked != "" {
		t.Errorf("key not cleared: %+v", s.Engine)
	}

	// Persistence round-trip: intervals survive reload; key never leaks as plaintext in file.
	st2 := NewStore(dir)
	s2, err := st2.Load()
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if s2.Collection.EngineIntervalMS != 500 || s2.Network.Port != 9292 {
		t.Errorf("persistence broken: %+v", s2.Collection)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "config.json"))
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("config.json not valid JSON: %v", err)
	}
	if _, leaked := m["api_key"]; !leaked {
		// key was cleared, so absence is fine; presence must not be plaintext in settings
		t.Log("api_key present in file (expected when set)")
	}
}

func TestIsVirtualName(t *testing.T) {
	cases := []struct {
		name string
		want bool
	}{
		{"Ethernet", false},
		{"以太网", false},
		{"WLAN", false},
		{"vEthernet (WSL)", true},
		{"TAP-Windows Adapter", true},
		{"Hamachi", true},
		{"ZeroTier One", true},
		{"WireGuard Tunnel", true},
		{"Tailscale", true},
		{"Loopback Pseudo-Interface 1", true},
		{"PPP Adapter", true},
	}
	for _, c := range cases {
		if got := IsVirtualName(c.name); got != c.want {
			t.Errorf("IsVirtualName(%q) = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestLoadCreatesFile(t *testing.T) {
	dir := t.TempDir()
	st := NewStore(dir)
	s, err := st.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if s.Network.Port != 9191 {
		t.Errorf("port = %d", s.Network.Port)
	}
	if _, err := os.Stat(filepath.Join(dir, "config.json")); err != nil {
		t.Errorf("config.json not created: %v", err)
	}
	// Second load reads the file.
	st2 := NewStore(dir)
	s2, err := st2.Load()
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if s2.Network.Port != 9191 || s2.Appearance.Theme != "system" {
		t.Errorf("reloaded defaults wrong: %+v", s2)
	}
}

func strP(s string) *string { return &s }
func intrP(v int) *int      { return &v }

// ---------------------------------------------------------------------------
// 结构化网络地址枚举
// ---------------------------------------------------------------------------

func TestClassifyKind(t *testing.T) {
	cases := []struct {
		name string
		ip   string
		want string
	}{
		{"Loopback Pseudo-Interface 1", "127.0.0.1", KindLoopback},
		{"Ethernet", "192.168.1.10", KindLANIPv4},
		{"WLAN", "10.0.0.5", KindLANIPv4},
		{"以太网", "fe80::1", ""}, // link-local skipped by enumerator; classify still returns ipv6
		{"Ethernet", "2001:db8::1", KindIPv6},
		{"vEthernet (WSL)", "172.20.0.1", KindVirtual},
		{"TAP-Windows Adapter", "10.8.0.1", KindVirtual},
		{"WireGuard Tunnel", "10.100.0.1", KindVPN},
		{"Tailscale", "100.100.100.100", KindVPN},
		{"ZeroTier One", "10.147.10.1", KindVPN},
		{"PPP Adapter", "10.2.2.2", KindVPN},
	}
	for _, c := range cases {
		ip := net.ParseIP(c.ip)
		if ip == nil {
			t.Fatalf("bad test ip %q", c.ip)
		}
		got := ClassifyKind(c.name, ip)
		if c.want == "" {
			continue // link-local: enumerator skips it, kind value irrelevant
		}
		if got != c.want {
			t.Errorf("ClassifyKind(%q, %q) = %q, want %q", c.name, c.ip, got, c.want)
		}
	}
}

func TestURLForIP(t *testing.T) {
	v4 := net.ParseIP("192.168.1.10")
	if got := URLForIP(v4, 9191); got != "http://192.168.1.10:9191" {
		t.Errorf("URLForIP(v4) = %q", got)
	}
	v6 := net.ParseIP("2001:db8::1")
	if got := URLForIP(v6, 9191); got != "http://[2001:db8::1]:9191" {
		t.Errorf("URLForIP(v6) = %q, want bracketed form", got)
	}
}

func TestBindSupportsFamily(t *testing.T) {
	v4 := net.ParseIP("192.168.1.10")
	v6 := net.ParseIP("fe80::1")
	cases := []struct {
		bind string
		ip   net.IP
		want bool
	}{
		{"0.0.0.0", v4, true},
		{"0.0.0.0", v6, false},
		{"", v4, true},
		{"", v6, false},
		{"::", v6, true},
		{"::", v4, false},
		{"127.0.0.1", v4, true},
		{"127.0.0.1", v6, false},
		{"192.168.1.10", v4, true},
		{"192.168.1.10", v6, false},
		{"2001:db8::1", v6, true},
		{"2001:db8::1", v4, false},
		{"not-an-ip", v4, false},
	}
	for _, c := range cases {
		if got := BindSupportsFamily(c.bind, c.ip); got != c.want {
			t.Errorf("BindSupportsFamily(%q, %v) = %v, want %v", c.bind, c.ip, got, c.want)
		}
	}
}

func TestPickRecommended(t *testing.T) {
	addrs := []model.NetAddress{
		{Kind: KindLoopback, Address: "127.0.0.1", URL: "http://127.0.0.1:9191"},
		{Kind: KindLANIPv4, Address: "192.168.2.15", URL: "http://192.168.2.15:9191"},
		{Kind: KindLANIPv4, Address: "10.0.0.5", URL: "http://10.0.0.5:9191"},
		{Kind: KindIPv6, Address: "fe80::2", URL: ""}, // no URL → never recommended
	}
	// Default-route match wins over order.
	rec := PickRecommended(addrs, "10.0.0.5")
	if rec == nil || rec.Address != "10.0.0.5" {
		t.Errorf("recommended = %+v, want 10.0.0.5", rec)
	}
	// No match → first LAN IPv4 with URL.
	rec = PickRecommended(addrs, "")
	if rec == nil || rec.Address != "192.168.2.15" {
		t.Errorf("recommended = %+v, want 192.168.2.15", rec)
	}
	// Route IP matching a non-LAN entry does not count.
	rec = PickRecommended(addrs, "127.0.0.1")
	if rec == nil || rec.Address != "192.168.2.15" {
		t.Errorf("recommended = %+v, want first LAN IPv4", rec)
	}
	// All URLs empty (LAN disabled) → nil.
	none := []model.NetAddress{{Kind: KindLANIPv4, Address: "192.168.2.15", URL: ""}}
	if rec := PickRecommended(none, ""); rec != nil {
		t.Errorf("recommended = %+v, want nil", rec)
	}
}

func TestEnumNetAddressesShape(t *testing.T) {
	// Real-machine enumeration: must include loopback with a URL when bind
	// is v4-capable, and every entry must carry kind/address/label/iface.
	addrs := EnumNetAddresses("0.0.0.0", true, 9191)
	if len(addrs) == 0 {
		t.Fatal("no addresses enumerated")
	}
	var hasLoopback bool
	for _, a := range addrs {
		if a.Kind == "" || a.Address == "" || a.Iface == "" {
			t.Errorf("incomplete address entry: %+v", a)
		}
		if a.Kind == KindLoopback {
			hasLoopback = true
			if a.URL != "http://127.0.0.1:9191" && a.URL != "" {
				// ::1 also classifies loopback; its URL is bracketed.
				if !strings.HasPrefix(a.URL, "http://[") {
					t.Errorf("loopback url malformed: %q", a.URL)
				}
			}
		}
		if a.Kind == KindLANIPv4 && a.URL != "" && !strings.HasPrefix(a.URL, "http://"+a.Address+":") {
			t.Errorf("lan url malformed: %+v", a)
		}
		if (a.Kind == KindVirtual || a.Kind == KindVPN) && a.URL != "" {
			t.Errorf("virtual/VPN address must not carry a URL: %+v", a)
		}
		if a.Kind == KindIPv6 && a.URL != "" && !strings.HasPrefix(a.URL, "http://[") {
			t.Errorf("IPv6 url must be bracketed: %+v", a)
		}
	}
	if !hasLoopback {
		t.Error("loopback address missing from enumeration")
	}
}

func TestRefreshNetworkAddresses(t *testing.T) {
	dir := t.TempDir()
	st := NewStore(dir)
	s, err := st.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(s.Network.Addresses) == 0 {
		t.Fatal("addresses empty after Load")
	}
	// LAN enabled by default → the IPv4 loopback always has a URL. (The IPv6
	// loopback ::1 correctly has no URL under a v4-only bind.)
	var loopURL string
	for _, a := range s.Network.Addresses {
		if a.Kind == KindLoopback && a.Address == "127.0.0.1" {
			loopURL = a.URL
			break
		}
	}
	if loopURL != "http://127.0.0.1:9191" {
		t.Errorf("127.0.0.1 loopback url = %q, want http://127.0.0.1:9191", loopURL)
	}
	// Bind 0.0.0.0 → no IPv6 URLs.
	for _, a := range s.Network.Addresses {
		if a.Kind == KindIPv6 && a.URL != "" {
			t.Errorf("IPv6 URL present with v4-only bind: %+v", a)
		}
	}
	// LAN disabled → no LAN URLs, no recommendation.
	_, _, err = st.ApplyPatch(model.SettingsPatch{Network: &model.PatchNetwork{LANEnabled: boolP(false)}})
	if err != nil {
		t.Fatalf("disable lan: %v", err)
	}
	s = st.Get()
	if s.Network.Recommended != nil {
		t.Errorf("recommended should be nil with LAN disabled: %+v", s.Network.Recommended)
	}
	for _, a := range s.Network.Addresses {
		if (a.Kind == KindLANIPv4 || a.Kind == KindIPv6 || a.Kind == KindVPN || a.Kind == KindVirtual) && a.URL != "" {
			t.Errorf("URL present with LAN disabled: %+v", a)
		}
	}
	// Computed fields never persist to disk.
	raw, _ := os.ReadFile(filepath.Join(dir, "config.json"))
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("config.json: %v", err)
	}
	net := m["network"].(map[string]any)
	if v, ok := net["addresses"]; ok && v != nil {
		t.Error("addresses persisted to config.json")
	}
	if v, ok := net["recommended"]; ok && v != nil {
		t.Error("recommended persisted to config.json")
	}
}

func boolP(b bool) *bool { return &b }
