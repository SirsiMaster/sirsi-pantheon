//go:build !darwin && !linux

package verdict

import (
	"fmt"
	"time"
)

func newestWrite(string) (time.Time, error) {
	return time.Time{}, fmt.Errorf("recent-write scan unsupported on this platform")
}
