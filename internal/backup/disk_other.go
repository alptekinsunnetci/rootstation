//go:build !linux

package backup

func free(string) int64 { return -1 }
