//go:build !linux

package video

func residentMemory() int64 { return 0 }
