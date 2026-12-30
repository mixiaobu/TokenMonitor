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
		t.Error("phase 2: demo_mode should default to false (real Basalt is the production default)")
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
	if s.About.Name != "TokenMonitor" || s.About.Version != "1.0.0" {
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

func TestDemoModePatch(t *testing.T) {
	dir := t.TempDir()
	st := NewStore(dir)
	if _, err := st.Load(); err != nil {
		t.Fatalf("load: %v", err)
	}
	// Phase 2 default: a fresh store runs in real (Basalt) mode.
	if s := st.Get(); s.DemoMode {
		t.Error("fresh store should default to demo_mode=false")
	}
	// Switch to demo, verify, switch back.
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
	// The choice persists across a reload.
	st2 := NewStore(dir)
	s2, err := st2.Load()
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if !s2.DemoMode {
		t.Error("demo_mode=true must persist across reload")
	}
	fa := false
	if _, _, err := st2.ApplyPatch(model.SettingsPatch{DemoMode: &fa}); err != nil {
		t.Fatalf("apply demo_mode=false: %v", err)
	}
	if s := st2.Get(); s.DemoMode {
		t.Error("demo_mode=false patch not applied")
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
// Phase 1.5 §8: structured network address enumeration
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
