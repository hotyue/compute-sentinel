//go:build windows

package nvidia

import (
	"os/exec"
	"syscall"
)

// applySysProcAttr 在 Windows 上给 nvidia-smi 子进程加 CREATE_NO_WINDOW (0x08000000)。
// agent 以无控制台方式运行时，每次调用控制台程序都会闪出一个控制台窗口，
// 该标志让 Windows 创建隐藏控制台，避免每 5 秒闪窗。
const createNoWindow = 0x08000000

func applySysProcAttr(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
}