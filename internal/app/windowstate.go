package app

// 窗口尺寸位置记忆(任务书 §11)。
//
// 存储:%APPDATA%\TokenMonitor\window-state.json(与 config.json 同目录,
// 由 config.Store.Dir() 给出;测试用临时 Store 时自动隔离)。
// 字段:物理像素位置(GetWindowRect 左上角)+ 逻辑像素尺寸(物理 × 96/DPI,
// 与 wails options.Width/Height 同语义,跨显示器 DPI 变化时视觉尺寸一致)+
// 是否最大化 + 保存时 DPI/显示器名(诊断用)。
//
// 生命周期:OnStartup 时 Restore(同步,窗口已创建、内容未加载,几乎无闪烁)
// + Start(轮询 goroutine);窗口移动/调整/关闭时防抖落盘(见 windowstate_windows.go
// 的 700ms 稳定期),OnBeforeClose 时同步落盘;隐藏收托(Shutdown)后恢复显示
// 时 Resume 重启轮询。不持久化「最小化」状态:上次最小化的窗口下次正常显示。
//
// Win32 采样/恢复在 windowstate_windows.go(构建标签 windows),非 Windows
// 为空实现(windowstate_other.go),本文件保持平台无关、可单测。

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// windowStateFile 是窗口状态在数据目录下的文件名。
const windowStateFile = "window-state.json"

// WindowState 是持久化的窗口几何(见文件头注释的单位约定)。
type WindowState struct {
	X         int    `json:"x"`         // 物理像素,GetWindowRect 左上角
	Y         int    `json:"y"`         // 物理像素
	Width     int    `json:"width"`     // 逻辑像素(96 DPI 基准)
	Height    int    `json:"height"`    // 逻辑像素
	Maximized bool   `json:"maximized"` // 上次是否处于最大化
	DPI       int    `json:"dpi"`       // 保存时的窗口 DPI(诊断用)
	Monitor   string `json:"monitor"`   // 保存时的显示器设备名(诊断用)
}

// saneGeometry 校验几何值在合理范围(防损坏文件把窗口放到荒谬位置/尺寸)。
func (s WindowState) saneGeometry() bool {
	const maxAbs = 200000 // 超大虚拟桌面/多显示器拼接的边界
	if s.Width < 200 || s.Width > 20000 || s.Height < 150 || s.Height > 20000 {
		return false
	}
	if s.X < -maxAbs || s.X > maxAbs || s.Y < -maxAbs || s.Y > maxAbs {
		return false
	}
	return true
}

// loadWindowState 读取窗口状态文件。文件不存在/损坏/几何非法时返回 ok=false,
// 调用方应按「无历史状态」处理(用 wails options 的默认尺寸),绝不报错退出。
// 容忍 UTF-8 BOM(应用自己写的文件无 BOM,但用户/工具手改可能带上)。
func loadWindowState(path string) (WindowState, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return WindowState{}, false
	}
	raw = trimUTF8BOM(raw)
	var s WindowState
	if err := json.Unmarshal(raw, &s); err != nil {
		return WindowState{}, false
	}
	if !s.saneGeometry() {
		return WindowState{}, false
	}
	return s, true
}

// trimUTF8BOM 去掉 UTF-8 BOM(PowerShell 5.1 的 Set-Content -Encoding UTF8
// 等工具会带上;Go 自己写的文件没有)。
func trimUTF8BOM(b []byte) []byte {
	if len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		return b[3:]
	}
	return b
}

// saveWindowState 原子写窗口状态(先写 .tmp 再 rename,避免半个 JSON)。
// 目录不存在时创建。失败只返回错误,由调用方决定是否容忍(轮询路径容忍)。
func saveWindowState(path string, s WindowState) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// WorkArea 是一块显示器的工作区(物理像素,排除任务栏等占用)。
type WorkArea struct {
	Left   int
	Top    int
	Right  int
	Bottom int
}

// Width/Height 是工作区尺寸。
func (w WorkArea) Width() int  { return w.Right - w.Left }
func (w WorkArea) Height() int { return w.Bottom - w.Top }

// clampWindowToWorkArea 把窗口位置收敛到工作区可见范围内(任务书 §11:
// 显示器断开/分辨率变化后窗口不能跑到屏幕外)。规则:
//   - 窗口能完整放进工作区:位置收敛到 [Left, Right-w] × [Top, Bottom-h];
//   - 放不下(工作区比窗口小):锚到工作区左上角(标题栏始终可见)。
//
// 纯函数,便于单测;Win32 侧负责取工作区与下发 SetWindowPos。
func clampWindowToWorkArea(x, y, w, h int, wa WorkArea) (int, int) {
	if w <= wa.Width() {
		if x < wa.Left {
			x = wa.Left
		}
		if x > wa.Right-w {
			x = wa.Right - w
		}
	} else {
		x = wa.Left
	}
	if h <= wa.Height() {
		if y < wa.Top {
			y = wa.Top
		}
		if y > wa.Bottom-h {
			y = wa.Bottom - h
		}
	} else {
		y = wa.Top
	}
	return x, y
}
