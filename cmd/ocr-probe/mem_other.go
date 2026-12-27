//go:build !windows

package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// processPeakMemoryMB 在 Linux 上从 /proc/<pid>/status 读取 VmHWM（峰值常驻内存，MB）。
func processPeakMemoryMB(pid int) float64 {
	if pid <= 0 {
		return 0
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "VmHWM:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				if kb, err := strconv.ParseFloat(fields[1], 64); err == nil {
					return round1(kb / 1024)
				}
			}
		}
	}
	return 0
}
