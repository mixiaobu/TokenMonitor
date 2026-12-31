//go:build !windows

package tray

// 非 Windows 空实现:让调用方(main.go / internal/app)无需构建标签即可使用,
// 行为约定为 New 成功、SetTooltip/Remove 均为 no-op。
// 当前项目只交付 Windows 单 EXE,本文件仅保证可移植构建与单测通过。

// Tray 是非 Windows 下的空托盘句柄。
type Tray struct{}

// New 在非 Windows 上永远成功,返回空托盘(图标与菜单不可用)。
func New(_ Callbacks) (*Tray, error) { return &Tray{}, nil }

// SetTooltip 在非 Windows 上为空操作。
func (t *Tray) SetTooltip(_ string) {}

// Remove 在非 Windows 上为空操作,幂等。
func (t *Tray) Remove() {}
