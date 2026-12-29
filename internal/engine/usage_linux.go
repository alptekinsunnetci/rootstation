package engine

import (
	"fmt"
	"os"
	"syscall"
)

func processUsage() (cpuSeconds float64, rss int64) {
	var ru syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &ru) == nil {
		cpuSeconds = float64(ru.Utime.Nano()+ru.Stime.Nano()) / 1e9
	}
	if b, err := os.ReadFile("/proc/self/statm"); err == nil {
		var size, resident int64
		fmt.Sscan(string(b), &size, &resident)
		rss = resident * int64(os.Getpagesize())
	}
	return cpuSeconds, rss
}
