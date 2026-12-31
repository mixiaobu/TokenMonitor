//go:build !windows

package app

// 非 Windows 平台的浏览器打开(本项目只发布 Windows,此文件仅为交叉编译
// 完整性存在):exec 调用系统打开命令。

import (
	"os/exec"
	"runtime"
)

func openBrowser(url string) error {
	if runtime.GOOS == "darwin" {
		return exec.Command("open", url).Start()
	}
	return exec.Command("xdg-open", url).Start()
}
