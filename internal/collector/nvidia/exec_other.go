//go:build !windows

package nvidia

import "os/exec"

// applySysProcAttr 非 Windows 平台无需处理（Linux agent 通常随 systemd 运行，无闪窗问题）。
func applySysProcAttr(c *exec.Cmd) {}