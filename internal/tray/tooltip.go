package tray

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

// TooltipData 是悬停提示所需的最小数据快照(纯基础类型,不依赖 hub/采集器,
// 由调用方在采集侧组装后传入 FormatTooltip / SetTooltip)。
type TooltipData struct {
	ModelName    string   // 当前模型名;空串时提示中省略模型行
	EngineOnline bool     // 引擎是否在线
	DecodeTps    *float64 // 生成吞吐 tok/s;nil 或 0 视为无生成
	PrefillTps   *float64 // 预填充吞吐 tok/s;nil 或 0 视为无预填充
	Running      *int     // 并发请求数;nil 按 0 显示
	SlotsTotal   *int     // 槽位总数;nil 按 0 显示
	TodayUsage   int64    // 今日 Token 用量
}

const (
	tooltipModelMaxRunes = 20 // 模型名超过该长度截断为前 17 runes + "…"
	tooltipEllipsis      = "…"
	tooltipKeepRunes     = 17
)

// FormatTooltip 按任务书 §四 规则生成悬停提示文案(多行,\n 分隔):
//   - 引擎离线:     TokenMonitor / 引擎离线 / 今日用量 {y}
//   - 在线生成中:   TokenMonitor / {模型} / 生成吞吐 {x} tok/s · 并发 {r}/{t} / 今日用量 {y}
//   - 在线仅预填充: 第三行为 预填充 {x} tok/s · 并发 {r}/{t}
//   - 在线空闲:     第三行为 空闲 · 并发 {r}/{t}
//
// 判定顺序:decode 非 nil 且 >0 → 生成中;否则 prefill 非 nil 且 >0 → 预填充;
// 其余(含 decode=nil/0 且无并发)→ 空闲。
//
// 模型名超过 20 runes 截断为前 17 runes + "…",保证后两行关键数据可见;
// 模型名为空时省略模型行。数值口径与前端 format.ts 一致(Go 侧独立实现):
// 吞吐 <10000 保留 ≤2 位小数(向下截断、去尾零、千分位),≥10000 用 K/M/B/T
// 缩写(1000 进制);今日用量 <1000 原样整数,≥1000 起用 K/M/B/T 缩写
// (1000→"1 K"、999999→"999.99 K"、1000000→"1 M",与前端 formatTokenUsage 相同)。
func FormatTooltip(d TooltipData) string {
	var b strings.Builder
	b.WriteString("TokenMonitor")
	if !d.EngineOnline {
		b.WriteString("\n引擎离线")
		b.WriteString("\n今日用量 " + formatTodayUsage(d.TodayUsage))
		return b.String()
	}
	if name := truncateModelName(d.ModelName); name != "" {
		b.WriteString("\n" + name)
	}
	b.WriteString("\n" + formatEngineLine(d))
	b.WriteString("\n今日用量 " + formatTodayUsage(d.TodayUsage))
	return b.String()
}

// formatEngineLine 生成第三行:生成中 / 预填充 / 空闲三档。
func formatEngineLine(d TooltipData) string {
	concurrency := fmt.Sprintf("并发 %d/%d", derefInt(d.Running), derefInt(d.SlotsTotal))
	if v := derefFloat(d.DecodeTps); v > 0 {
		return "生成吞吐 " + formatThroughput(v) + " tok/s · " + concurrency
	}
	if v := derefFloat(d.PrefillTps); v > 0 {
		return "预填充 " + formatThroughput(v) + " tok/s · " + concurrency
	}
	return "空闲 · " + concurrency
}

// truncateModelName 截断过长模型名(>20 runes → 前 17 runes + "…"),
// 空串返回空串(调用方据此省略模型行)。
func truncateModelName(name string) string {
	if utf8.RuneCountInString(name) <= tooltipModelMaxRunes {
		return name
	}
	runes := []rune(name)
	return string(runes[:tooltipKeepRunes]) + tooltipEllipsis
}

// compactTiers 是 1000 进制的紧凑单位档(与前端 format.ts DECIMAL_TIERS 同序)。
var compactTiers = []struct {
	div  int64
	unit string
}{
	{1_000_000_000_000, "T"},
	{1_000_000_000, "B"},
	{1_000_000, "M"},
	{1_000, "K"},
}

// formatTodayUsage 今日 Token 用量:<1000 原样整数(千分位);
// ≥1000 按 1000 进制 K/M/B/T 缩写。缩写主体用 int64 整数运算
// (floor(n×100÷档基) → 两位小数去尾零),避免浮点误差把 82.35 M 截成 82.34 M。
func formatTodayUsage(n int64) string {
	if n < 0 {
		// 用量理论上非负;负值按绝对值选档、保留符号(与前端一致)。
		if n == math.MinInt64 {
			return "-9223372036854775808"
		}
		return "-" + formatTodayUsage(-n)
	}
	if n < 1000 {
		return groupThousands(strconv.FormatInt(n, 10))
	}
	for _, tier := range compactTiers {
		if n >= tier.div {
			// n×100 可能溢出 int64(n > 9.2e16 时),该量级的 token 用量不现实,
			// 溢出时退化为浮点路径(误差可忽略)。
			if n > math.MaxInt64/100 {
				return formatCompactFloat(float64(n), tier)
			}
			hundredths := n * 100 / tier.div
			q, rem := hundredths/100, hundredths%100
			if rem == 0 {
				return strconv.FormatInt(q, 10) + " " + tier.unit
			}
			frac := strconv.FormatInt(rem, 10)
			if len(frac) == 1 {
				frac = "0" + frac
			}
			frac = strings.TrimRight(frac, "0")
			return strconv.FormatInt(q, 10) + "." + frac + " " + tier.unit
		}
	}
	return groupThousands(strconv.FormatInt(n, 10))
}

// formatCompactFloat 是 formatTodayUsage 的浮点兜底路径(仅溢出场景使用)。
func formatCompactFloat(v float64, tier struct {
	div  int64
	unit string
}) string {
	return truncDecimals(v/float64(tier.div), 2) + " " + tier.unit
}

// formatThroughput 吞吐 tok/s:<10000 保留 ≤2 位小数(向下截断、去尾零、
// 千分位,与前端 formatThroughput 口径一致);≥10000 用 K/M/B/T 缩写
// (10000→"10 K"、12567→"12.56 K"、1250000→"1.25 M")。
func formatThroughput(v float64) string {
	abs := v
	sign := ""
	if v < 0 {
		sign, abs = "-", -v
	}
	if abs < 10000 {
		return sign + truncDecimals(abs, 2)
	}
	// 选档后主体恒 <1000(档基取最大满足者),truncDecimals 的千分位不会触发。
	for _, tier := range compactTiers {
		if abs >= float64(tier.div) {
			return sign + truncDecimals(abs/float64(tier.div), 2) + " " + tier.unit
		}
	}
	return sign + truncDecimals(abs, 2)
}

// truncDecimals 把 v 向下截断到 decimals 位小数(字符串截断而非浮点舍入,
// 先输出高精度再切位,避免 82.35×100 的浮点误差截成 82.34)、去尾零、
// 整数部分千分位。
func truncDecimals(v float64, decimals int) string {
	s := strconv.FormatFloat(v, 'f', decimals+6, 64)
	intPart, fracPart := s, ""
	if i := strings.IndexByte(s, '.'); i >= 0 {
		intPart, fracPart = s[:i], s[i+1:]
		if len(fracPart) > decimals {
			fracPart = fracPart[:decimals]
		}
		fracPart = strings.TrimRight(fracPart, "0")
	}
	out := groupThousands(intPart)
	if fracPart != "" {
		out += "." + fracPart
	}
	return out
}

// groupThousands 给整数部分加千位分隔(每 3 位一组,与前端一致)。
func groupThousands(s string) string {
	if len(s) <= 3 {
		return s
	}
	var b strings.Builder
	pre := len(s) % 3
	if pre == 0 {
		pre = 3
	}
	b.WriteString(s[:pre])
	for i := pre; i < len(s); i += 3 {
		b.WriteByte(',')
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

func derefFloat(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

func derefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}
