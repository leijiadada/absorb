//go:build windows

package main

import (
	"os/exec"
	"syscall"
)

// hideConsole 防止 Windows 控制台子进程（poppler / RapidOCR-json）弹出黑框。
func hideConsole(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000 | 0x00000008, // CREATE_NO_WINDOW | DETACHED_PROCESS
	}
}
