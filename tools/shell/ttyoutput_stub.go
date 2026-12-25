//go:build !linux && !darwin && !windows

package shell

import (
	"context"
	"os"
)

const liveVbashOutput = false

func newVbashDisplay(context.Context, *os.File) func(bool) func([]byte) { return nil }
