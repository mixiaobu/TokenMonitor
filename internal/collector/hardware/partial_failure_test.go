// partial_failure_test.go — v1.0.2 契约 §7（B 侧）：硬件采集部分失败/停摆时
// system 事件的发射节奏与时间戳准确性。
//
// 核查结论对应的行为钉死：
//   - GPU 读取失败 → system 事件照发（按采样节奏）、CollectedAt = 本次 tick
//     时刻（更新）、失败 GPU 的动态字段保持 null；其余子系统健康 →
//     last_sample_at 照常推进（采样仍算成功）；
//   - 全部子系统失败（采集器实质停摆）→ 事件仍照发、CollectedAt 照常更新
//     （采集器存活信号，前端过期判定读 collected_at），而 last_sample_at /
//     samples 冻结（无数据信号，前端数据新鲜度读 last_sample_at）——两个
//     时间戳各司其职，均准确。
//
// 既有覆盖（Agent F §19 套件）：单 GPU Sample 错误的字段隔离、NVML init 失败、
// LastError 仅反映当前 tick、引擎离线独立性（TestHardwareSamplingIndependent
// OfEngine）。本文件只补「部分失败下事件发射 + 时间戳」这一契约 §7 缺口。
package hardware

import (
	"errors"
	"testing"
	"time"

	"tokenmonitor/internal/model"
)

// TestGPUSampleFailureStillEmitsFreshSystemEvent：单 GPU 读取失败 → system
// 事件照发、CollectedAt 为本次采样时刻、失败 GPU 字段隔离、last_sample_at
// 照常推进（其他子系统健康）。
func TestGPUSampleFailureStillEmitsFreshSystemEvent(t *testing.T) {
	b := twoGPUHealthy()
	b.Devices[1].SampleErr = errors.New("nvml: sample failed on device 1")
	r := newRig(t, b)

	before := time.Now().UnixMilli()
	st := r.tick()
	after := time.Now().UnixMilli()

	evs := r.rec.systemEvents()
	if len(evs) != 1 {
		t.Fatalf("system 事件数 = %d，want 1（GPU 失败不得静默事件发射）", len(evs))
	}
	snap, ok := evs[0].Data.(model.SystemStatus)
	if !ok {
		t.Fatalf("事件数据类型 %T，want model.SystemStatus", evs[0].Data)
	}
	if snap.CollectedAt < before || snap.CollectedAt > after {
		t.Errorf("CollectedAt = %d，want [%d, %d]（本次采样时刻，GPU 失败不冻结）",
			snap.CollectedAt, before, after)
	}
	if snap.GPUs[1].Error == nil || snap.GPUs[1].Util != nil {
		t.Errorf("失败 GPU 未在事件中隔离: error=%v util=%v", snap.GPUs[1].Error, snap.GPUs[1].Util)
	}
	if st.Status.LastSampleAt == 0 {
		t.Error("last_sample_at = 0：单 GPU 失败时其他子系统健康，采样仍计成功")
	}
	if st.Status.LastSampleAt != snap.CollectedAt {
		t.Errorf("last_sample_at = %d ≠ CollectedAt = %d（同一成功采样）", st.Status.LastSampleAt, snap.CollectedAt)
	}
}

// TestAllSubsystemsFailureEmitsWithFrozenLastSampleAt：全部子系统失败（采集器
// 实质停摆）→ 事件仍照发、CollectedAt 照常更新（存活信号），last_sample_at /
// samples 冻结（无数据信号）。前端 §7 过期判定依赖这两个字段的不同语义。
func TestAllSubsystemsFailureEmitsWithFrozenLastSampleAt(t *testing.T) {
	b := twoGPUHealthy()
	b.InitErr = errors.New("nvml: dll not found") // GPU 枚举整体不可用
	r := newRig(t, b)
	r.sys.cpuPctFn = func() (*float64, error) { return nil, errors.New("cpu: percent unavailable") }
	r.sys.memFn = func() (totalB, usedB, availB *int64, err error) {
		return nil, nil, nil, errors.New("mem: unavailable")
	}
	r.sys.swapFn = func() (totalB, usedB *int64, err error) {
		return nil, nil, errors.New("swap: unavailable")
	}

	before := time.Now().UnixMilli()
	st := r.tick()
	after := time.Now().UnixMilli()

	if st.Status.NVMLAvailable || st.Status.CPUOK || st.Status.MemOK {
		t.Errorf("子系统标志未全为 false: nvml=%v cpu=%v mem=%v",
			st.Status.NVMLAvailable, st.Status.CPUOK, st.Status.MemOK)
	}
	if st.Status.LastSampleAt != 0 || st.Status.Samples != 0 {
		t.Errorf("无任何成功子系统时 last_sample_at/samples 必须冻结: %d/%d，want 0/0",
			st.Status.LastSampleAt, st.Status.Samples)
	}
	if st.Status.LastError == nil {
		t.Error("全失败时 LastError = nil，want 非空")
	}

	evs := r.rec.systemEvents()
	if len(evs) != 1 {
		t.Fatalf("system 事件数 = %d，want 1（全失败不得静默事件发射——采集器存活信号）", len(evs))
	}
	snap, ok := evs[0].Data.(model.SystemStatus)
	if !ok {
		t.Fatalf("事件数据类型 %T，want model.SystemStatus", evs[0].Data)
	}
	if snap.CollectedAt < before || snap.CollectedAt > after {
		t.Errorf("CollectedAt = %d，want [%d, %d]（事件照发、时间戳照常更新）",
			snap.CollectedAt, before, after)
	}
}
