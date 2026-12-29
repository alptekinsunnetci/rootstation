//go:build !linux

package engine

func processUsage() (cpuSeconds float64, rss int64) { return 0, 0 }
