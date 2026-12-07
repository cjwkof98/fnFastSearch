//go:build windows

package metrics

import (
	"path/filepath"
	"syscall"
	"unsafe"
)

var (
	kernel32                 = syscall.NewLazyDLL("kernel32.dll")
	psapi                    = syscall.NewLazyDLL("psapi.dll")
	procGetCurrentProcess    = kernel32.NewProc("GetCurrentProcess")
	procGetProcessTimes      = kernel32.NewProc("GetProcessTimes")
	procGetSystemTimes       = kernel32.NewProc("GetSystemTimes")
	procGlobalMemoryStatusEx = kernel32.NewProc("GlobalMemoryStatusEx")
	procGetProcessMemoryInfo = psapi.NewProc("GetProcessMemoryInfo")
)

// memoryStatusEx 对应 MEMORYSTATUSEX。
type memoryStatusEx struct {
	length               uint32
	memoryLoad           uint32
	totalPhys            uint64
	availPhys            uint64
	totalPageFile        uint64
	availPageFile        uint64
	totalVirtual         uint64
	availVirtual         uint64
	availExtendedVirtual uint64
}

// processMemoryCounters 对应 PROCESS_MEMORY_COUNTERS（64 位 cb=72）。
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

func currentProcess() uintptr {
	h, _, _ := procGetCurrentProcess.Call()
	return h
}

// readRaw Windows：GetProcessTimes / GetProcessMemoryInfo / GetSystemTimes / GlobalMemoryStatusEx。
// 磁盘繁忙度无廉价可靠来源，disks 留空（前端显示 —）。
func readRaw() (raw, error) {
	var r raw
	h := currentProcess()
	var creation, exit, kernel, user syscall.Filetime
	if ret, _, _ := procGetProcessTimes.Call(h, uintptr(unsafe.Pointer(&creation)), uintptr(unsafe.Pointer(&exit)), uintptr(unsafe.Pointer(&kernel)), uintptr(unsafe.Pointer(&user))); ret != 0 {
		r.procSec = (float64(kernel.Nanoseconds()) + float64(user.Nanoseconds())) / 1e9
		r.procOK = true
	}
	var pmc processMemoryCounters
	pmc.cb = uint32(unsafe.Sizeof(pmc))
	if ret, _, _ := procGetProcessMemoryInfo.Call(h, uintptr(unsafe.Pointer(&pmc)), uintptr(pmc.cb)); ret != 0 {
		r.rss = int64(pmc.workingSetSize)
	}
	var idle, k2, u2 syscall.Filetime
	if ret, _, _ := procGetSystemTimes.Call(uintptr(unsafe.Pointer(&idle)), uintptr(unsafe.Pointer(&k2)), uintptr(unsafe.Pointer(&u2))); ret != 0 {
		r.sysIdle = float64(idle.Nanoseconds()) / 1e9
		r.sysTotal = (float64(k2.Nanoseconds()) + float64(u2.Nanoseconds())) / 1e9
		r.sysOK = true
	}
	var ms memoryStatusEx
	ms.length = uint32(unsafe.Sizeof(ms))
	if ret, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&ms))); ret != 0 {
		r.memTotal = int64(ms.totalPhys)
		r.memUsed = int64(ms.totalPhys - ms.availPhys)
	}
	r.disks = map[string]diskRaw{}
	return r, nil
}

// resolveDisks Windows：按盘符列出（无繁忙度数据）。
func resolveDisks(targets []Target, r raw) []diskSel {
	var out []diskSel
	seen := map[string]bool{}
	for _, t := range targets {
		vol := filepath.VolumeName(filepath.Clean(t.Dir))
		if vol == "" {
			continue
		}
		key := vol + "|" + t.Use
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, diskSel{dev: vol, mount: vol + string(filepath.Separator), use: t.Use})
	}
	return out
}