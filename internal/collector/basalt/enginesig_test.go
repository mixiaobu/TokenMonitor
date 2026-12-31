// enginesig_test.go — 引擎事件签名的速度敏感性（v1.0.2 发布前专项）。
//
// 背景：稳定生成期间状态/槽位不变而速度逐 tick 变化；签名不含速度则不发射
// engine 事件，前端顶部「当前生成速度」停留在过期值（用户实机反馈）。
// 空闲时速度恒定（idle → 0），签名不变，不产生事件风暴。
package basalt

import (
	"context"
	"testing"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/model"
)

// TestEngineSigSpeedSensitivity 签名纯函数：速度变化 → 签名变化；
// 亚精度（1 位小数内）抖动 → 签名不变；速度缺省与有值 → 签名不同。
func TestEngineSigSpeedSensitivity(t *testing.T) {
	st := model.EngineStatus{Online: true}
	base := engineSigLocked(st, model.F64(10.0), nil)
	if engineSigLocked(st, model.F64(20.0), nil) == base {
		t.Fatal("速度变化必须改变签名")
	}
	if engineSigLocked(st, model.F64(10.04), nil) != base {
		t.Fatal("1 位小数内的抖动不应改变签名（避免无意义事件）")
	}
	if engineSigLocked(st, nil, nil) == base {
		t.Fatal("速度缺省与有值必须改变签名")
	}
}

// speedMetricsDoc 构造指定状态/速度的完整 /metrics 文档（复用 fixtures 的
// metricsDoc 全键形状，fakeEngine.SetMetrics 的入参）。
func speedMetricsDoc(state string, tokS float64) map[string]any {
	return metricsDoc(
		map[string]any{"model": "test-model", "commit": "abc"},
		map[string]any{"state": state, "generated": 0, "tok_s": tokS},
		[]any{},
		map[string]any{"since": 1000, "requests": 0},
		0,
	)
}

// TestEngineEventFiresOnSpeedChange 集成级：稳定生成期间仅速度变化（状态/槽位
// 不变）必须发射 engine 事件；速度恒定且旧采样滑出 3s 平滑窗后不再发射。
func TestEngineEventFiresOnSpeedChange(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	l := &recordingListener{}
	hub := collector.NewCollectorHub(newTestCollector(t, fe, db))
	hub.AddListener(l)
	hub.Start(context.Background(), func() (int, int) { return 50, 50 })
	defer hub.Stop()

	// 稳态生成 tok_s=10：连接事件之后建立基线。
	fe.SetMetrics(speedMetricsDoc("generating", 10))
	got := l.engineEventsAfter(t, 0, 5*time.Second)
	if len(got) == 0 {
		t.Fatal("连接后无 engine 事件")
	}
	mark := func() int {
		l.mu.Lock()
		defer l.mu.Unlock()
		return len(l.events)
	}()

	// 仅速度变化（10 → 20）：必须发射 engine 事件（前端速度及时更新）。
	fe.SetMetrics(speedMetricsDoc("generating", 20))
	if evts := l.engineEventsAfter(t, mark, 2*time.Second); len(evts) == 0 {
		t.Fatal("稳定生成期间速度变化未发射 engine 事件——前端顶部速度会停留过期值")
	}

	// 速度恒定：等旧采样滑出 3s 平滑窗后，签名不再变化 → 无事件风暴。
	time.Sleep(3500 * time.Millisecond)
	mark2 := func() int {
		l.mu.Lock()
		defer l.mu.Unlock()
		return len(l.events)
	}()
	time.Sleep(600 * time.Millisecond)
	if evts := l.engineEventsAfter(t, mark2, 50*time.Millisecond); len(evts) != 0 {
		t.Fatalf("速度恒定期间仍发射 %d 个 engine 事件（事件风暴）", len(evts))
	}
}
