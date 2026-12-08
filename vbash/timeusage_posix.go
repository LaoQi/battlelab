//go:build linux || darwin

package vbash

import (
	"syscall"
	"time"
)

func rusageNow() (user, sys time.Duration) {
	var self syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &self); err == nil {
		user += timevalDuration(self.Utime)
		sys += timevalDuration(self.Stime)
	}
	var children syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_CHILDREN, &children); err == nil {
		user += timevalDuration(children.Utime)
		sys += timevalDuration(children.Stime)
	}
	return user, sys
}

func timevalDuration(tv syscall.Timeval) time.Duration {
	return time.Duration(int64(tv.Sec))*time.Second + time.Duration(int64(tv.Usec))*time.Microsecond
}
