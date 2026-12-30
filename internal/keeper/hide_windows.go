package keeper

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// hide starts the program without a console window.
func hide(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
}
