package app

// 窗口状态持久化的单元测试(任务书 §11):clamp 规则、JSON 往返、损坏/
// 缺失文件的降级。纯逻辑部分与平台无关,Win32 采样/恢复在集成层面验证。

import (
	"os"
	"path/filepath"
	"testing"
)

func TestClampWindowToWorkArea(t *testing.T) {
	wa := WorkArea{Left: 0, Top: 0, Right: 1920, Bottom: 1040} // 典型 1080p 工作区
	cases := []struct {
		name         string
		x, y, w, h   int
		area         WorkArea
		wantX, wantY int
	}{
		{"界内不动", 100, 100, 1280, 860, wa, 100, 100},
		{"左溢出收敛", -500, 100, 1280, 860, wa, 0, 100},
		{"右溢出收敛", 1500, 100, 1280, 860, wa, 1920 - 1280, 100},
		{"下溢出收敛", 100, 900, 1280, 860, wa, 100, 1040 - 860},
		{"上溢出收敛", 100, -300, 1280, 860, wa, 100, 0},
		{"宽超工作区锚左边", 500, 100, 2500, 860, wa, 0, 100},
		{"高超工作区锚上边", 100, 500, 1280, 1500, wa, 100, 0},
		{"副屏负坐标", -2560, -200, 1280, 860, WorkArea{Left: -2560, Top: 0, Right: 0, Bottom: 1040}, -2560, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gx, gy := clampWindowToWorkArea(c.x, c.y, c.w, c.h, c.area)
			if gx != c.wantX || gy != c.wantY {
				t.Errorf("clamp(%d,%d,%dx%d) = (%d,%d), want (%d,%d)",
					c.x, c.y, c.w, c.h, gx, gy, c.wantX, c.wantY)
			}
		})
	}
}

func TestWindowStateRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "window-state.json")
	in := WindowState{
		X: 100, Y: 50, Width: 1280, Height: 860,
		Maximized: false, DPI: 144, Monitor: `\\.\DISPLAY2`,
	}
	if err := saveWindowState(path, in); err != nil {
		t.Fatalf("save: %v", err)
	}
	out, ok := loadWindowState(path)
	if !ok {
		t.Fatal("load: ok=false, want true")
	}
	if out != in {
		t.Errorf("roundtrip = %+v, want %+v", out, in)
	}
	// 原子写不应留下 .tmp 残留。
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Errorf(".tmp leftover still present (err=%v)", err)
	}
}

func TestWindowStateMissingOrCorrupt(t *testing.T) {
	dir := t.TempDir()
	// 缺失文件 → ok=false,不报错。
	if _, ok := loadWindowState(filepath.Join(dir, "nope.json")); ok {
		t.Error("missing file: ok=true, want false")
	}
	// 损坏 JSON → ok=false。
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := loadWindowState(bad); ok {
		t.Error("corrupt file: ok=true, want false")
	}
	// 几何非法(宽 0)→ ok=false。
	zero := filepath.Join(dir, "zero.json")
	if err := os.WriteFile(zero, []byte(`{"x":0,"y":0,"width":0,"height":0}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := loadWindowState(zero); ok {
		t.Error("insane geometry: ok=true, want false")
	}
	// save 自动建目录。
	nested := filepath.Join(dir, "a", "b", "window-state.json")
	if err := saveWindowState(nested, WindowState{Width: 800, Height: 600}); err != nil {
		t.Fatalf("save nested: %v", err)
	}
	if _, ok := loadWindowState(nested); !ok {
		t.Error("nested save then load: ok=false, want true")
	}
}

func TestWindowStateBOMTolerant(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "window-state.json")
	// 带 UTF-8 BOM 的合法状态(模拟 PowerShell Set-Content 写入)必须能加载。
	body := []byte("\xEF\xBB\xBF" + `{"x":120,"y":90,"width":1000,"height":680,"maximized":true,"dpi":96,"monitor":"m"}`)
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	out, ok := loadWindowState(path)
	if !ok {
		t.Fatal("BOM file: ok=false, want true")
	}
	if !out.Maximized || out.Width != 1000 || out.Height != 680 {
		t.Errorf("BOM file decoded wrong: %+v", out)
	}
}
