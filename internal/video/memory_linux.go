package video

import (
	"fmt"
	"os"
)

func residentMemory() (rss int64) {
	if b, err := os.ReadFile("/proc/self/statm"); err == nil {
		var size, resident int64
		fmt.Sscan(string(b), &size, &resident)
		rss = resident * int64(os.Getpagesize())
	}
	return rss
}
