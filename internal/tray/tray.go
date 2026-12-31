// Package tray 提供 Windows 原生系统托盘图标:隐藏消息窗口 + Shell_NotifyIconW,
// 支持左键/双击打开主窗口、右键菜单(打开/浏览器/退出)、悬停提示、
// Explorer 重启(TaskbarCreated)后自动恢复图标、关机/注销时触发退出。
//
// 平台实现拆分:
//   - tray.go        本文件,跨平台公共定义(Callbacks)与包文档;
//   - tray_windows.go  Windows 实现(//go:build windows),专用 OS 线程跑消息循环;
//   - tray_other.go    非 Windows 空实现(//go:build !windows),New 成功、其余 no-op。
package tray

// Callbacks 是托盘交互回调。全部在托盘消息线程上被调用,
// 必须快速返回(不得阻塞超过数毫秒;重活由调用方自行 go 出去)。
type Callbacks struct {
	Open    func() // 托盘左键单击/双击、菜单「打开 TokenMonitor」→ 显示并激活主窗口(幂等)
	Browser func() // 菜单「浏览器打开」→ 系统默认浏览器打开有效 HTTP 地址
	Exit    func() // 菜单「退出」、WM_QUERYENDSESSION → 完整退出流程(幂等)
}
