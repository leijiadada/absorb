//go:build windows

package main

import (
	"syscall"
	"unsafe"
)

const processQueryLimitedInformation = 0x1000

type processMemoryCounters struct {
	cb                         uint32
	pageFaultCount             uint32
	peakWorkingSetSize         uintptr
	workingSetSize             uintptr
	quotaPeakPagedPoolUsage    uintptr
	quotaPagedPoolUsage        uintptr
	quotaPeakNonPagedPoolUsage uintptr
	quotaNonPagedPoolUsage     uintptr
	pagefileUsage              uintptr
	peakPagefileUsage          uintptr
}

var (
	modPsapi              = syscall.NewLazyDLL("psapi.dll")
	procGetProcessMemInfo = modPsapi.NewProc("GetProcessMemoryInfo")
)

// processPeakMemoryMB 查询指定 Windows 进程的峰值工作集内存（MB）；失败返回 0。
func processPeakMemoryMB(pid int) float64 {
	if pid <= 0 {
		return 0
	}
	h, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		return 0
	}
	defer func() { _ = syscall.CloseHandle(h) }()

	var pmc processMemoryCounters
	pmc.cb = uint32(unsafe.Sizeof(pmc))
	r1, _, _ := procGetProcessMemInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&pmc)), uintptr(pmc.cb))
	if r1 == 0 {
		return 0
	}
	return round1(float64(pmc.peakWorkingSetSize) / (1024 * 1024))
}
