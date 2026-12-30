package config

// PHASE5 task 1: settings hot-update classification — PatchEffect.
//
// These tests pin the contract the HTTP layer (Agent C's putSettings) acts
// on: which of the 11 settings take effect immediately (and HOW — re-listen,
// collector rebuild, or pure re-read), and which patch families must NEVER
// trigger an effect (same-value patches, presentation-only settings, loop-
// re-read intervals/retentions).
//
// The 11 settings (task brief):
//
//	① engine.base_url      ② engine.api_key     ③ collection.engine_interval_ms
//	④ collection.hardware_interval_ms           ⑤ demo_mode
//	⑥ network.lan_enabled  ⑦ network.port       ⑧ network.bind_address
//	⑨ collection.history_retention_days         ⑩ collection.request_retention_days
//	⑪ appearance.theme
//
// Expected classification (PatchEffect doc, config.go:297-314):
//   - RListen: ⑦/⑧ when the EFFECTIVE listen address changed.
//   - Rebuild: ⑤ any switch; ①/②/slots in REAL mode only (the basalt
//     collector binds them at build time; the mock collector ignores them).
//   - Everything else (③④⑥⑨⑩⑪ + same-value patches): no flags — hot by
//     construction (hub re-reads intervals every loop, prune re-reads
//     retention every cycle, theme/LAN are presentation-only).
//   - RestartRequired: none today.

import (
	"errors"
	"fmt"
	"testing"

	"tokenmonitor/internal/model"
)

func newPatchTestStore(t *testing.T) *Store {
	t.Helper()
	st := NewStore(t.TempDir())
	if _, err := st.Load(); err != nil {
		t.Fatalf("load: %v", err)
	}
	return st
}

func pbool(v bool) *bool    { return &v }
func pint(v int) *int       { return &v }
func pstr(v string) *string { return &v }

// noEffect asserts the effect carries no flags at all.
func noEffect(t *testing.T, name string, eff PatchEffect) {
	t.Helper()
	if eff.RListen || eff.Rebuild || eff.RestartRequired {
		t.Errorf("%s: effect = %+v, want all-hot (no flags)", name, eff)
	}
}

// TestPatchEffect_LoopAndPresentationSettings covers ③④⑥⑨⑩⑪: patches that
// must carry NO effect flags — they take effect by re-reading on the next
// loop/tick/cycle or by SSE push, never by rebuild/re-listen/restart.
func TestPatchEffect_LoopAndPresentationSettings(t *testing.T) {
	st := newPatchTestStore(t)
	cur := st.Get()

	cases := []struct {
		name  string
		patch model.SettingsPatch
	}{
		{"③ engine interval", model.SettingsPatch{
			Collection: &model.PatchCollection{EngineIntervalMS: pint(cur.Collection.EngineIntervalMS + 500)},
		}},
		{"④ hardware interval", model.SettingsPatch{
			Collection: &model.PatchCollection{HardwareIntervalMS: pint(cur.Collection.HardwareIntervalMS + 500)},
		}},
		{"⑥ LAN on", model.SettingsPatch{
			Network: &model.PatchNetwork{LANEnabled: pbool(true)},
		}},
		{"⑥ LAN off", model.SettingsPatch{
			Network: &model.PatchNetwork{LANEnabled: pbool(false)},
		}},
		{"⑨ history retention", model.SettingsPatch{
			Collection: &model.PatchCollection{HistoryRetentionDays: pint(cur.Collection.HistoryRetentionDays + 7)},
		}},
		{"⑩ request retention", model.SettingsPatch{
			Collection: &model.PatchCollection{RequestRetentionDays: pint(cur.Collection.RequestRetentionDays + 7)},
		}},
		{"⑪ theme light", model.SettingsPatch{
			Appearance: &model.PatchAppearance{Theme: pstr("light")},
		}},
		{"⑪ theme dark", model.SettingsPatch{
			Appearance: &model.PatchAppearance{Theme: pstr("dark")},
		}},
	}
	for _, c := range cases {
		_, eff, err := st.ApplyPatchEx(c.patch)
		if err != nil {
			t.Fatalf("%s: ApplyPatchEx: %v", c.name, err)
		}
		noEffect(t, c.name, eff)
	}

	// Invalid theme → ValidationError, and NOTHING else in the store moves.
	before := st.Get()
	_, _, err := st.ApplyPatchEx(model.SettingsPatch{
		Appearance: &model.PatchAppearance{Theme: pstr("sepia")},
	})
	if err == nil {
		t.Fatalf("invalid theme: expected error")
	}
	var ve *ValidationError
	if !errors.As(err, &ve) || ve.Field != "appearance.theme" {
		t.Fatalf("invalid theme: err = %v (%T), want ValidationError{appearance.theme}", err, err)
	}
	after := st.Get()
	if after.Appearance.Theme != before.Appearance.Theme {
		t.Errorf("invalid theme changed persisted theme: %q → %q", before.Appearance.Theme, after.Appearance.Theme)
	}
}

// TestPatchEffect_ListenSettings covers ⑦⑧: port/bind changes that actually
// move the effective listen address → RListen + ListenAddr; same-value or
// LAN-only patches → no flags.
func TestPatchEffect_ListenSettings(t *testing.T) {
	st := newPatchTestStore(t)
	cur := st.Get()
	if cur.Network.Port < 1024 || cur.Network.Port > 65534 {
		t.Fatalf("test precondition: default port %d out of usable range", cur.Network.Port)
	}

	// ⑦ port change → RListen with the exact new address.
	newPort := cur.Network.Port + 1
	_, eff, err := st.ApplyPatchEx(model.SettingsPatch{Network: &model.PatchNetwork{Port: &newPort}})
	if err != nil {
		t.Fatalf("port patch: %v", err)
	}
	if !eff.RListen {
		t.Errorf("⑦ port %d→%d: RListen = false, want true", cur.Network.Port, newPort)
	}
	wantAddr := fmt.Sprintf("%s:%d", cur.Network.BindAddress, newPort)
	if eff.ListenAddr != wantAddr {
		t.Errorf("ListenAddr = %q, want %q", eff.ListenAddr, wantAddr)
	}
	if eff.Rebuild || eff.RestartRequired {
		t.Errorf("⑦ port change: unexpected flags %+v", eff)
	}

	// Same port again → strict classification says NO re-listen (the stress
	// tests hammer this path 20×; a false RListen would churn listeners).
	_, eff, err = st.ApplyPatchEx(model.SettingsPatch{Network: &model.PatchNetwork{Port: &newPort}})
	if err != nil {
		t.Fatalf("same-port patch: %v", err)
	}
	if eff.RListen {
		t.Errorf("⑦ same-value port patch: RListen = true, want false (strict classification)")
	}

	// ⑧ bind address change → RListen.
	otherBind := "0.0.0.0"
	if cur.Network.BindAddress == "0.0.0.0" {
		otherBind = "127.0.0.1"
	}
	_, eff, err = st.ApplyPatchEx(model.SettingsPatch{Network: &model.PatchNetwork{BindAddress: &otherBind}})
	if err != nil {
		t.Fatalf("bind patch: %v", err)
	}
	if !eff.RListen || eff.ListenAddr != fmt.Sprintf("%s:%d", otherBind, newPort) {
		t.Errorf("⑧ bind → %s: eff = %+v, want RListen on %s:%d", otherBind, eff, otherBind, newPort)
	}

	// Same bind again → no flags.
	_, eff, err = st.ApplyPatchEx(model.SettingsPatch{Network: &model.PatchNetwork{BindAddress: &otherBind}})
	if err != nil {
		t.Fatalf("same-bind patch: %v", err)
	}
	if eff.RListen {
		t.Errorf("⑧ same-value bind patch: RListen = true, want false")
	}

	// Invalid port → ValidationError; store keeps the previous listen state.
	_, _, err = st.ApplyPatchEx(model.SettingsPatch{Network: &model.PatchNetwork{Port: pint(80)}})
	if err == nil {
		t.Fatalf("port 80: expected validation error (range 1024-65535)")
	}
	got := st.Get()
	if got.Network.Port != newPort {
		t.Errorf("failed port patch changed port: %d, want %d", got.Network.Port, newPort)
	}
}

// TestPatchEffect_RebuildClassification covers ⑤①②+slots in both modes:
// demo↔real always rebuilds; engine base URL / API key / slots interval
// rebuild ONLY in real mode (the basalt collector binds them at build time;
// the mock collector ignores them — a later switch to real picks the current
// values up through the demo-change rebuild).
func TestPatchEffect_RebuildClassification(t *testing.T) {
	st := newPatchTestStore(t)
	if st.Get().DemoMode {
		t.Fatalf("test precondition: default mode must be real")
	}

	// ⑤ demo → real... (we start real) flip to demo: Rebuild.
	_, eff, err := st.ApplyPatchEx(model.SettingsPatch{DemoMode: pbool(true)})
	if err != nil {
		t.Fatalf("demo on: %v", err)
	}
	if !eff.Rebuild || eff.RListen || eff.RestartRequired {
		t.Errorf("⑤ demo on: eff = %+v, want Rebuild only", eff)
	}

	// DEMO mode: ①②+slots changes must NOT rebuild (mock ignores them).
	newURL := "http://127.0.0.5:9092/"
	_, eff, err = st.ApplyPatchEx(model.SettingsPatch{Engine: &model.PatchEngine{BaseURL: &newURL}})
	if err != nil {
		t.Fatalf("demo base_url: %v", err)
	}
	if eff.Rebuild {
		t.Errorf("① in demo mode: Rebuild = true, want false (mock collector ignores engine settings)")
	}
	_, eff, err = st.ApplyPatchEx(model.SettingsPatch{Engine: &model.PatchEngine{APIKey: pstr("sk-demo-key")}})
	if err != nil {
		t.Fatalf("demo api key: %v", err)
	}
	if eff.Rebuild {
		t.Errorf("② in demo mode: Rebuild = true, want false")
	}
	_, eff, err = st.ApplyPatchEx(model.SettingsPatch{Collection: &model.PatchCollection{SlotsIntervalMS: pint(4000)}})
	if err != nil {
		t.Fatalf("demo slots: %v", err)
	}
	if eff.Rebuild {
		t.Errorf("slots in demo mode: Rebuild = true, want false")
	}

	// ⑤ back to real: Rebuild — and the new basalt collector picks up the
	// demo-mode values just set (base URL / key / slots).
	_, eff, err = st.ApplyPatchEx(model.SettingsPatch{DemoMode: pbool(false)})
	if err != nil {
		t.Fatalf("demo off: %v", err)
	}
	if !eff.Rebuild {
		t.Errorf("⑤ real mode restored: Rebuild = false, want true")
	}
	got := st.Get()
	if got.Engine.BaseURL != newURL {
		t.Errorf("demo-mode base_url not carried into real mode: %q", got.Engine.BaseURL)
	}

	// REAL mode: ① change → Rebuild; same value → none.
	otherURL := "http://127.0.0.6:9093/"
	_, eff, err = st.ApplyPatchEx(model.SettingsPatch{Engine: &model.PatchEngine{BaseURL: &otherURL}})
	if err != nil {
		t.Fatalf("real base_url: %v", err)
	}
	if !eff.Rebuild {
		t.Errorf("① in real mode: Rebuild = false, want true (basalt binds base URL at build)")
	}
	_, eff, err = st.ApplyPatchEx(model.SettingsPatch{Engine: &model.PatchEngine{BaseURL: &otherURL}})
	if err != nil {
		t.Fatalf("same real base_url: %v", err)
	}
	if eff.Rebuild {
		t.Errorf("① same-value patch in real mode: Rebuild = true, want false")
	}

	// ② key set → change → clear, each with the right rebuild verdict.
	_, eff, err = st.ApplyPatchEx(model.SettingsPatch{Engine: &model.PatchEngine{APIKey: pstr("sk-real-key")}})
	if err != nil {
		t.Fatalf("real api key set: %v", err)
	}
	if !eff.Rebuild {
		t.Errorf("② set key in real mode: Rebuild = false, want true")
	}
	_, eff, err = st.ApplyPatchEx(model.SettingsPatch{Engine: &model.PatchEngine{APIKey: pstr("sk-real-key")}})
	if err != nil {
		t.Fatalf("same real api key: %v", err)
	}
	if eff.Rebuild {
		t.Errorf("② same-value key patch: Rebuild = true, want false")
	}
	_, eff, err = st.ApplyPatchEx(model.SettingsPatch{Engine: &model.PatchEngine{APIKey: pstr("")}})
	if err != nil {
		t.Fatalf("clear real api key: %v", err)
	}
	if !eff.Rebuild {
		t.Errorf("② clearing a set key: Rebuild = false, want true")
	}
	if st.Get().Engine.APIKeySet {
		t.Errorf("② cleared key still reports api_key_set")
	}
	// Clearing an ALREADY-empty key → no rebuild (strict).
	_, eff, err = st.ApplyPatchEx(model.SettingsPatch{Engine: &model.PatchEngine{APIKey: pstr("")}})
	if err != nil {
		t.Fatalf("clear empty api key: %v", err)
	}
	if eff.Rebuild {
		t.Errorf("② clearing an empty key: Rebuild = true, want false")
	}

	// slots: change → Rebuild (real); same → none.
	_, eff, err = st.ApplyPatchEx(model.SettingsPatch{Collection: &model.PatchCollection{SlotsIntervalMS: pint(5000)}})
	if err != nil {
		t.Fatalf("real slots: %v", err)
	}
	if !eff.Rebuild {
		t.Errorf("slots change in real mode: Rebuild = false, want true (basalt binds slots at build)")
	}
	_, eff, err = st.ApplyPatchEx(model.SettingsPatch{Collection: &model.PatchCollection{SlotsIntervalMS: pint(5000)}})
	if err != nil {
		t.Fatalf("same real slots: %v", err)
	}
	if eff.Rebuild {
		t.Errorf("slots same-value patch: Rebuild = true, want false")
	}

	// ⑤ same-value demo patch → no rebuild (strict classification; the demo
	// stress test relies on this for its 20 genuine flips only).
	_, eff, err = st.ApplyPatchEx(model.SettingsPatch{DemoMode: pbool(false)})
	if err != nil {
		t.Fatalf("same demo value: %v", err)
	}
	if eff.Rebuild {
		t.Errorf("⑤ same-value demo patch: Rebuild = true, want false")
	}
}

// TestApplyPatchEx_ValidationFailureCommitsNothing pins the atomic-commit
// fix: settings AND the API key are worked on as copies and committed
// together, so a patch carrying a valid key change plus an invalid port (or
// any other invalid field) leaves BOTH untouched — in memory and on disk.
func TestApplyPatchEx_ValidationFailureCommitsNothing(t *testing.T) {
	dir := t.TempDir()
	st := NewStore(dir)
	if _, err := st.Load(); err != nil {
		t.Fatalf("load: %v", err)
	}

	_, _, err := st.ApplyPatchEx(model.SettingsPatch{
		Engine:  &model.PatchEngine{APIKey: pstr("sk-atomic"), BaseURL: pstr("http://127.0.0.9:9090/")},
		Network: &model.PatchNetwork{Port: pint(80)}, // invalid: < 1024
	})
	if err == nil {
		t.Fatalf("expected validation error for port 80")
	}
	var ve *ValidationError
	if !errors.As(err, &ve) || ve.Field != "network.port" {
		t.Fatalf("err = %v (%T), want ValidationError{network.port}", err, err)
	}

	// In-memory: neither the key nor the base URL moved.
	got := st.Get()
	if got.Engine.APIKeySet {
		t.Errorf("api key committed despite patch failure (atomicity broken)")
	}
	if got.Engine.BaseURL != DefaultBaseURL {
		t.Errorf("base_url committed despite patch failure: %q", got.Engine.BaseURL)
	}
	if got.Network.Port == 80 {
		t.Errorf("invalid port leaked into settings")
	}

	// On disk: a FRESH store sees the original state.
	fresh := NewStore(dir)
	if _, err := fresh.Load(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	freshGot := fresh.Get()
	if freshGot.Engine.APIKeySet || freshGot.Engine.BaseURL != DefaultBaseURL {
		t.Errorf("failed patch leaked to disk: key_set=%v base_url=%q",
			freshGot.Engine.APIKeySet, freshGot.Engine.BaseURL)
	}
}

// TestApplyPatchEx_PersistsAllEleven round-trips every one of the 11 settings
// through a patch and verifies a FRESH store reloads them all — the
// "config corruption / reload" invariant under real patch traffic.
// 例外:demo_mode 补丁值(⑤)在加载时归一化为 false(正式版始终真实采集)。
func TestApplyPatchEx_PersistsAllEleven(t *testing.T) {
	dir := t.TempDir()
	st := NewStore(dir)
	if _, err := st.Load(); err != nil {
		t.Fatalf("load: %v", err)
	}

	_, _, err := st.ApplyPatchEx(model.SettingsPatch{
		DemoMode: pbool(true), // ⑤
		Engine: &model.PatchEngine{ // ①②
			BaseURL: pstr("http://10.0.0.5:8080/"),
			APIKey:  pstr("sk-persist-test"),
		},
		Collection: &model.PatchCollection{ // ③④⑨⑩
			EngineIntervalMS:     pint(1500),
			HardwareIntervalMS:   pint(3000),
			RequestRetentionDays: pint(14),
			HistoryRetentionDays: pint(30),
		},
		Network: &model.PatchNetwork{ // ⑥⑦⑧
			LANEnabled:  pbool(true),
			Port:        pint(9292),
			BindAddress: pstr("0.0.0.0"),
		},
		Appearance: &model.PatchAppearance{Theme: pstr("dark")}, // ⑪
	})
	if err != nil {
		t.Fatalf("patch: %v", err)
	}

	fresh := NewStore(dir)
	got, err := fresh.Load()
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	checks := []struct {
		name string
		ok   bool
	}{
		{"① base_url", got.Engine.BaseURL == "http://10.0.0.5:8080/"},
		{"② api_key (masked+set)", got.Engine.APIKeySet && got.Engine.BaseURL != ""},
		{"③ engine interval", got.Collection.EngineIntervalMS == 1500},
		{"④ hardware interval", got.Collection.HardwareIntervalMS == 3000},
		{"⑤ demo_mode (加载归一化为 false)", !got.DemoMode},
		{"⑥ lan_enabled", got.Network.LANEnabled},
		{"⑦ port", got.Network.Port == 9292},
		{"⑧ bind_address", got.Network.BindAddress == "0.0.0.0"},
		{"⑨ history retention", got.Collection.HistoryRetentionDays == 30},
		{"⑩ request retention", got.Collection.RequestRetentionDays == 14},
		{"⑪ theme", got.Appearance.Theme == "dark"},
	}
	for _, c := range checks {
		if !c.ok {
			t.Errorf("reload mismatch: %s", c.name)
		}
	}
	// The key round-tripped on disk too (masked view only proves APIKeySet;
	// a second patch carrying the SAME key must not rebuild — that only holds
	// if the key was truly persisted).
	_, eff, err := fresh.ApplyPatchEx(model.SettingsPatch{Engine: &model.PatchEngine{APIKey: pstr("sk-persist-test")}})
	if err != nil {
		t.Fatalf("same-key patch after reload: %v", err)
	}
	if eff.Rebuild {
		t.Errorf("② key did not survive reload: same-value patch reports Rebuild")
	}
}

// TestApplyPatch_LegacyRestartFlag keeps the pre-phase-5 contract: the old
// ApplyPatch restart flag = RestartRequired || RListen, so Agent C's current
// pointer-based flow (and any other caller) sees restart=true exactly for
// listen-address changes and false for everything else.
func TestApplyPatch_LegacyRestartFlag(t *testing.T) {
	st := newPatchTestStore(t)

	_, restart, err := st.ApplyPatch(model.SettingsPatch{
		Appearance: &model.PatchAppearance{Theme: pstr("light")},
	})
	if err != nil {
		t.Fatalf("theme patch: %v", err)
	}
	if restart {
		t.Errorf("theme change: restart_required = true, want false")
	}

	_, restart, err = st.ApplyPatch(model.SettingsPatch{
		Network: &model.PatchNetwork{Port: pint(9393)},
	})
	if err != nil {
		t.Fatalf("port patch: %v", err)
	}
	if !restart {
		t.Errorf("port change: restart_required = false, want true (legacy RListen semantics)")
	}
}
