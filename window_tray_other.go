//go:build !windows

package main

import "github.com/wailsapp/wails/v3/pkg/application"

func hideWindowToTray(win *application.WebviewWindow) {
	win.Hide()
}

func showWindowFromTray(win *application.WebviewWindow) {
	if win.IsMinimised() {
		win.UnMinimise()
	}
	win.Show()
	win.Focus()
}
