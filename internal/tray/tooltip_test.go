package tray

import (
	"strings"
	"testing"
)

func f64(v float64) *float64 { return &v }
func i32(v int) *int         { return &v }

func TestFormatTooltip(t *testing.T) {
	cases := []struct {
		name string
		data TooltipData
		want string
	}{
		{
			name: "生成中",
			data: TooltipData{
				ModelName: "qwen3-32b", EngineOnline: true,
				DecodeTps: f64(12.34), PrefillTps: f64(300.5),
				Running: i32(2), SlotsTotal: i32(4), TodayUsage: 82350000,
			},
			want: "TokenMonitor\nqwen3-32b\n生成吞吐 12.34 tok/s · 并发 2/4\n今日用量 82.35 M",
		},
		{
			name: "decode 为 0 且 prefill>0 → 预填充",
			data: TooltipData{
				ModelName: "m", EngineOnline: true,
				DecodeTps: f64(0), PrefillTps: f64(1234.5),
				Running: i32(1), SlotsTotal: i32(2), TodayUsage: 999,
			},
			want: "TokenMonitor\nm\n预填充 1,234.5 tok/s · 并发 1/2\n今日用量 999",
		},
		{
			name: "空闲(decode/prefill 均 nil)",
			data: TooltipData{
				ModelName: "m", EngineOnline: true,
				Running: i32(0), SlotsTotal: i32(4), TodayUsage: 512300,
			},
			want: "TokenMonitor\nm\n空闲 · 并发 0/4\n今日用量 512.3 K",
		},
		{
			name: "引擎离线(不显示模型与吞吐)",
			data: TooltipData{
				ModelName: "m", EngineOnline: false,
				DecodeTps: f64(9.9), TodayUsage: 1234567890,
			},
			want: "TokenMonitor\n引擎离线\n今日用量 1.23 B",
		},
		{
			name: "超长模型名截断为 17 runes + …",
			data: TooltipData{
				ModelName: strings.Repeat("模", 25), EngineOnline: true, TodayUsage: 0,
			},
			want: "TokenMonitor\n" + strings.Repeat("模", 17) + "…\n空闲 · 并发 0/0\n今日用量 0",
		},
		{
			name: "空模型名省略模型行",
			data: TooltipData{
				ModelName: "", EngineOnline: true,
				DecodeTps: f64(5), TodayUsage: 7,
			},
			want: "TokenMonitor\n生成吞吐 5 tok/s · 并发 0/0\n今日用量 7",
		},
		{
			name: "nil 并发按 0 显示",
			data: TooltipData{
				ModelName: "x", EngineOnline: true,
				DecodeTps: f64(12.3), TodayUsage: 100,
			},
			want: "TokenMonitor\nx\n生成吞吐 12.3 tok/s · 并发 0/0\n今日用量 100",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := FormatTooltip(tc.data); got != tc.want {
				t.Errorf("FormatTooltip() =\n%q\nwant\n%q", got, tc.want)
			}
		})
	}
}

func TestFormatTodayUsage(t *testing.T) {
	cases := []struct {
		in   int64
		want string
	}{
		{0, "0"},
		{823, "823"},
		{999, "999"},
		{1000, "1 K"},
		{1500, "1.5 K"},
		{512300, "512.3 K"},
		{999999, "999.99 K"}, // 向下截断,绝不进位成 1 M
		{1000000, "1 M"},
		{1048576, "1.04 M"},
		{1500000, "1.5 M"},
		{82350000, "82.35 M"},
		{1234567890, "1.23 B"},
		{1234567890123, "1.23 T"},
	}
	for _, tc := range cases {
		if got := formatTodayUsage(tc.in); got != tc.want {
			t.Errorf("formatTodayUsage(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestFormatThroughput(t *testing.T) {
	cases := []struct {
		in   float64
		want string
	}{
		{0.5, "0.5"},
		{5, "5"},
		{12.345, "12.34"}, // 向下截断而非四舍五入
		{82.35, "82.35"},  // 浮点误差不得把边界值截错
		{1000, "1,000"},
		{9999.999, "9,999.99"},
		{10000, "10 K"},
		{12567, "12.56 K"},
		{1250000, "1.25 M"},
	}
	for _, tc := range cases {
		if got := formatThroughput(tc.in); got != tc.want {
			t.Errorf("formatThroughput(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestTruncateModelName(t *testing.T) {
	short := strings.Repeat("a", 20)
	if got := truncateModelName(short); got != short {
		t.Errorf("20 runes 不应截断: %q", got)
	}
	long := strings.Repeat("a", 21)
	if got, want := truncateModelName(long), strings.Repeat("a", 17)+"…"; got != want {
		t.Errorf("truncateModelName(21 runes) = %q, want %q", got, want)
	}
	if got := truncateModelName(""); got != "" {
		t.Errorf("空模型名应返回空串: %q", got)
	}
}
