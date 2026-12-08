//go:build windows

package vbash

import "time"

func rusageNow() (user, sys time.Duration) {
	return 0, 0
}
