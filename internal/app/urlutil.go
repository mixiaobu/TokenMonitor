package app

// 浏览器打开地址计算(任务书 §三)。纯函数,平台无关,可单测;
// ShellExecuteW 调用在 urlutil_windows.go / urlutil_other.go。

import (
	"fmt"
	"net"
	"strings"
)

// browserURL 根据监听配置计算默认浏览器应打开的地址(任务书 §三):
//   - 通配/空绑定(0.0.0.0、::、"")→ 回环地址(本机访问,不暴露网卡 IP);
//   - 具体 IPv4 → 原样;
//   - IPv6 字面量 → 加方括号 http://[addr]:port;
//   - 回环(127.0.0.1/::1)保持原样。
//
// 绑定地址来自 Store.Get() 的当前 Network 配置(端口热修改/网卡监听/仅局域网
// 监听都正确),禁止硬编码端口。
func browserURL(bindAddress string, port int) string {
	host := strings.TrimSpace(bindAddress)
	if host == "" || host == "0.0.0.0" || host == "::" || host == "[::]" {
		host = "127.0.0.1"
	}
	// IPv6 字面量加方括号;已带方括号的输入保持原样。
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil && ip.To4() == nil && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]"
	}
	return fmt.Sprintf("http://%s:%d", host, port)
}
