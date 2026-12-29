//go:build !linux

package video

func diskFree(string) int64 { return -1 }
