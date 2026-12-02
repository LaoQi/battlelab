package shell

import (
	"io"
	"os"
	"os/exec"

	"github.com/LaoQi/battlelab/tools/types"
)

type Lease = types.Lease

type Console = types.Console

type nullLease struct{}

func (nullLease) Stdin() *os.File { return nil }
func (nullLease) Release()        {}

type nullConsole struct{}

func (nullConsole) LendStdin() (Lease, error) { return nullLease{}, nil }

func (nullConsole) LendFull(cmd *exec.Cmd, capture io.Writer) (Lease, error) {
	return nil, ErrNoLend
}
