package app

import "testing"

// TestDecideCloseAction 覆盖 OnBeforeClose 的纯决策函数(任务书 §八):
// Exiting 放行退出;关闭收托开启且托盘可用 → 隐藏;其余(关闭收托关闭/
// 托盘创建失败回退,§七)→ 完整退出。
func TestDecideCloseAction(t *testing.T) {
	tests := []struct {
		name        string
		state       int32
		closeToTray bool
		trayOK      bool
		want        closeAction
	}{
		{"visible+收托开+托盘可用→隐藏", winVisible, true, true, closeHide},
		{"hidden+收托开+托盘可用→隐藏", winHidden, true, true, closeHide},
		{"Exiting→放行退出", winExiting, true, true, closeQuit},
		{"Exiting 优先于收托设置", winExiting, false, true, closeQuit},
		{"收托关→退出", winVisible, false, true, closeQuit},
		{"托盘不可用→退出(§七回退)", winVisible, true, false, closeQuit},
		{"收托关且托盘不可用→退出", winHidden, false, false, closeQuit},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := decideCloseAction(tt.state, tt.closeToTray, tt.trayOK); got != tt.want {
				t.Errorf("decideCloseAction(%d, %v, %v) = %v, want %v",
					tt.state, tt.closeToTray, tt.trayOK, got, tt.want)
			}
		})
	}
}
