//go:build !unix

package local

import (
	"context"
	"os/exec"
)

func configureProcess(*exec.Cmd) {}

func (*hostProcess) progressPipe(context.Context) func() { return func() {} }
