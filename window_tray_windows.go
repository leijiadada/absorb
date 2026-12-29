//go:build windows

package main

import (
	"sync"
	"syscall"

	"github.com/wailsapp/wails/v3/pkg/application"
)

const (
	winExStyleToolWindow = uintptr(0x00000080)
	winSWPNoSize         = uintptr(0x0001)
	winSWPNoMove         = uintptr(0x0002)
	winSWPNoZOrder       = uintptr(0x0004)
	winSWPNoActivate     = uintptr(0x0010)
	winSWPFrameChanged   = uintptr(0x0020)
	winGWLExStyle        = ^uintptr(19) // GWL_EXSTYLE (-20)
)

var (
	trayUser32              = syscall.NewLazyDLL("user32.dll")
	procTrayGetWindowLong   = trayUser32.NewProc("GetWindowLongPtrW")
	procTraySetWindowLong   = trayUser32.NewProc("SetWindowLongPtrW")
	procTraySetWindowPos    = trayUser32.NewProc("SetWindowPos")
	trayStyleMu             sync.Mutex
	traySavedExStyle        uintptr
	traySavedExStylePresent bool
)

// hideWindowToTray 隐藏无边框主窗到托盘：Wails v3 Windows 无边框窗带 WS_EX_APPWINDOW，
// 纯 SW_HIDE 在部分 Windows 10/11 环境下可能残留点击无响应的任务栏死按钮；
// 这里直接通过 Wails v3 的 NativeWindow() 拿到精确 HWND，隐藏前临时挂 WS_EX_TOOLWINDOW。
func hideWindowToTray(win *application.WebviewWindow) {
	if hwnd := uintptr(win.NativeWindow()); hwnd != 0 {
		trayStyleMu.Lock()
		if !traySavedExStylePresent {
			traySavedExStyle, _, _ = procTrayGetWindowLong.Call(hwnd, winGWLExStyle)
			traySavedExStylePresent = true
		}
		_, _, _ = procTraySetWindowLong.Call(hwnd, winGWLExStyle, traySavedExStyle|winExStyleToolWindow)
		trayStyleMu.Unlock()
	}
	win.Hide()
}

// showWindowFromTray 从托盘恢复主窗：先在隐藏态还原原始扩展样式（让任务栏在显示瞬间
// 重新评估按钮归属），再走 Wails v3 标准 UnMinimise / Show / Focus。
func showWindowFromTray(win *application.WebviewWindow) {
	if hwnd := uintptr(win.NativeWindow()); hwnd != 0 {
		trayStyleMu.Lock()
		if traySavedExStylePresent {
			_, _, _ = procTraySetWindowLong.Call(hwnd, winGWLExStyle, traySavedExStyle)
			_, _, _ = procTraySetWindowPos.Call(hwnd, 0, 0, 0, 0, 0,
				winSWPNoMove|winSWPNoSize|winSWPNoZOrder|winSWPNoActivate|winSWPFrameChanged)
		}
		trayStyleMu.Unlock()
	}
	if win.IsMinimised() {
		win.UnMinimise()
	}
	win.Show()
	win.Focus()
}
