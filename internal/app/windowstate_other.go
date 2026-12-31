//go:build !windows

package app

// 非 Windows 平台的窗口状态桩(任务书 §11 只要求 Windows)。
// 行为:Restore/Start/Shutdown 全部 no-op,应用保持 wails options 默认
// 几何运行。单独成文件 + 构建标签,保证 `go vet ./...` 跨平台编译通过。

// newWindowSession 返回一个全部操作为 no-op 的会话。
func newWindowSession(dataDir string) *windowSession {
	return &windowSession{}
}

// Restore 空操作。
func (ws *windowSession) Restore() {}

// Start 空操作。
func (ws *windowSession) Start() {}

// Shutdown 空操作。
func (ws *windowSession) Shutdown() {}

// Resume 空操作。
func (ws *windowSession) Resume() {}

// IsMinimized 恒 false(非 Windows 无窗口定位)。
func (ws *windowSession) IsMinimized() bool { return false }
