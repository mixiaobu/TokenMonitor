package tray

import "testing"

// 可移植生命周期测试:Windows 上走真实实现(图标由 tray_windows_test.go 的
// TestMain 注入),非 Windows 上走 tray_other.go 空实现(New 成功、其余 no-op)。

func TestTrayLifecycle(t *testing.T) {
	tr, err := New(Callbacks{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// 空实现与真实实现都不得 panic;空串 = 清除提示。
	tr.SetTooltip("TokenMonitor 测试提示")
	tr.SetTooltip("")
	tr.Remove()
}

func TestTrayRemoveIdempotent(t *testing.T) {
	tr, err := New(Callbacks{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	tr.Remove()
	tr.Remove() // 多次调用安全
	tr.Remove()
}

func TestTraySingletonAndReuse(t *testing.T) {
	tr, err := New(Callbacks{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// 未 Remove 前重复 New 必须报错(全局只允许一个托盘)。
	if _, err := New(Callbacks{}); err == nil {
		t.Fatal("重复 New 应返回错误")
	}
	tr.Remove()
	// Remove 之后 New 可再次成功。
	tr2, err := New(Callbacks{})
	if err != nil {
		t.Fatalf("Remove 后 New 失败: %v", err)
	}
	tr2.Remove()
}
