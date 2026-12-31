package app

import "testing"

// TestBrowserURL 覆盖任务书 §三 的全部分支:通配/空绑定→回环、IPv4 原样、
// IPv6 加括号、回环保持、端口跟随参数(禁止硬编码)。
func TestBrowserURL(t *testing.T) {
	tests := []struct {
		name string
		bind string
		port int
		want string
	}{
		{"空绑定回环", "", 9191, "http://127.0.0.1:9191"},
		{"IPv4通配回环", "0.0.0.0", 9191, "http://127.0.0.1:9191"},
		{"IPv6通配回环", "::", 8080, "http://127.0.0.1:8080"},
		{"带括号IPv6通配回环", "[::]", 8080, "http://127.0.0.1:8080"},
		{"IPv4回环保持", "127.0.0.1", 9191, "http://127.0.0.1:9191"},
		{"具体IPv4原样", "192.168.1.50", 9191, "http://192.168.1.50:9191"},
		{"IPv6回环加括号", "::1", 9191, "http://[::1]:9191"},
		{"IPv6已带括号保持", "[fe80::1]", 9191, "http://[fe80::1]:9191"},
		{"具体IPv6加括号", "fe80::1", 9191, "http://[fe80::1]:9191"},
		{"端口跟随参数", "0.0.0.0", 12345, "http://127.0.0.1:12345"},
		{"空白绑定回环", "   ", 9191, "http://127.0.0.1:9191"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := browserURL(tt.bind, tt.port); got != tt.want {
				t.Errorf("browserURL(%q, %d) = %q, want %q", tt.bind, tt.port, got, tt.want)
			}
		})
	}
}
