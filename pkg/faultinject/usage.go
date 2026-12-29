package faultinject

import (
	"io/fs"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

const (
	cgroupRoot    = "/sys/fs/cgroup"
	processStatus = "/proc/self/statm"
)

type containerLimits struct {
	memoryBytes int64
	cpuCores    float64
}

func readLimits(cgroup fs.FS) containerLimits {
	var limits containerLimits
	if raw, err := fs.ReadFile(cgroup, "memory.max"); err == nil {
		if value, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64); err == nil {
			limits.memoryBytes = value
		}
	}
	if raw, err := fs.ReadFile(cgroup, "cpu.max"); err == nil {
		fields := strings.Fields(string(raw))
		if len(fields) == 2 {
			quota, quotaErr := strconv.ParseFloat(fields[0], 64)
			period, periodErr := strconv.ParseFloat(fields[1], 64)
			if quotaErr == nil && periodErr == nil && period > 0 {
				limits.cpuCores = quota / period
			}
		}
	}
	return limits
}

func cpuSeconds() float64 {
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		return 0
	}
	return float64(usage.Utime.Nano()+usage.Stime.Nano()) / 1e9
}

func residentBytes() int64 {
	if raw, err := os.ReadFile(processStatus); err == nil {
		fields := strings.Fields(string(raw))
		if len(fields) > 1 {
			if pages, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
				return pages * int64(os.Getpagesize())
			}
		}
	}
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return int64(stats.Sys - stats.HeapReleased)
}
