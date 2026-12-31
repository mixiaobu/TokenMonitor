// partial_failure_test.go — v1.0.2 契约 §7（B 侧）：采集部分失败时的
// engine 事件发射与时间戳准确性。
//
// 核查结论对应的行为钉死：
//   - 引擎在线但某接口失败（/slots 挂、/metrics 正常）→ 连接态 online→partial
//     （Online 保持 true），engine 事件照发且携带准确的 LastError
//     （「部分接口不可用:…」）——engineSigLocked 含 LastError 后该转换不再静默；
//   - 恢复（partial→online）→ engine 事件照发、LastError 清空；
//   - 稳态（持续相同的失败/成功）→ 不重复发射（签名不变，错误文本无时变成分）。
//
// 引擎完全离线 / 采集器停摆的既有覆盖：phase5_engine_events_test.go（首失败
// 发射 offline、稳态静默）；停摆（无事件）由前端「3×采集间隔」过期判定兜底
// （契约 §7 A 侧），服务端无额外发射义务。
package basalt

import (
	"context"
	"strings"
	"testing"
	"time"
)

// TestPartialEndpointFailureEmitsEngineEvent：/slots 失败但 /metrics 正常 →
// partial 状态转换必须发射 engine 事件（Online=true + LastError 准确），
// 恢复时再次发射（LastError 清空），稳态静默。
func TestPartialEndpointFailureEmitsEngineEvent(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	c := newTestCollector(t, fe, db)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Start(ctx)
	defer c.Stop()
	clk := newClock()

	// 驱动到在线（首个 engine 事件 = online，Mode A 直接驱动不消费它）。
	driveOnline(t, c, clk)

	// /slots 开始失败：online → partial。Online 必须保持 true（核心数据仍流动），
	// 且必须发射携带 LastError 的 engine 事件——否则客户端顶部栏停留在过期的
	// 「在线」且永远看不到失败原因（契约 §7：engine 事件照发、last_error 准确）。
	fe.ForceStatus("/slots", 500)
	clk.Advance(2 * time.Second) // 越过 slots 间隔门控与首轮退避
	st, ok := engineEventOf(tick(t, c, clk.Now()))
	if !ok {
		t.Fatal("slots 失败（online→partial）未发射 engine 事件——客户端将停留在过期的在线状态且看不到 last_error")
	}
	if !st.Online {
		t.Errorf("partial 状态 Online = false，want true（核心 /metrics 仍健康）")
	}
	if msg := lastErrorString(st); !strings.Contains(msg, "部分接口不可用") {
		t.Errorf("partial 事件 LastError = %q，want 含「部分接口不可用」", msg)
	}

	// 平滑预热消费：受控时钟大步进会让旧采样滑出 3s 平滑窗（速度由有值变 nil），
	// 签名随之再变一次——先消费该事件再断言稳态静默（实时 1s tick 无此预热：
	// 采样始终在窗内，签名只随真实可观测变化移动）。
	clk.Advance(4 * time.Second)
	_ = tick(t, c, clk.Now())

	// 稳态 partial：同样的失败重复出现 → 不重复发射（错误文本无时变成分，
	// 签名不动；契约 §7「单次失败不翻转」的服务端对应物）。
	clk.Advance(3 * time.Second) // 越过第二轮退避（2s）→ slots 确实重fetch 并再次失败
	if st2, ok := engineEventOf(tick(t, c, clk.Now())); ok {
		t.Errorf("稳态 partial 重复发射 engine 事件: online=%v lastError=%q", st2.Online, lastErrorString(st2))
	}

	// 恢复：/slots 重新健康 → partial → online，engine 事件照发、LastError 清空。
	// 循环等待而非固定步进：失败退避可能已升级，固定 2s 不一定覆盖下次 fetch 时点。
	fe.ForceStatus("/slots", 0)
	ok = false
	for i := 0; i < 10 && !ok; i++ {
		clk.Advance(1 * time.Second)
		st, ok = engineEventOf(tick(t, c, clk.Now()))
	}
	if !ok {
		t.Fatal("slots 恢复（partial→online）未发射 engine 事件——客户端将带着过期的失败原因停留")
	}
	if !st.Online {
		t.Errorf("恢复后 Online = false，want true")
	}
	if st.LastError != nil {
		t.Errorf("恢复后 LastError = %q，want nil", *st.LastError)
	}

	// 稳态 online：不重复发射（同上有平滑预热消费）。
	clk.Advance(4 * time.Second)
	_ = tick(t, c, clk.Now())
	clk.Advance(3 * time.Second)
	if st2, ok := engineEventOf(tick(t, c, clk.Now())); ok {
		t.Errorf("稳态 online 重复发射 engine 事件: %+v", st2)
	}
}
