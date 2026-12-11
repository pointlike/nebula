//go:build !linux

package local

import (
	"context"
	"errors"
	"os/exec"
)

type Governor struct{}

func NewGovernor(root string, _ int64) (*Governor, error) {
	if root != "" {
		return nil, errors.New("cgroups require Linux")
	}
	return nil, nil
}
func (*Governor) Context(ctx context.Context) context.Context            { return ctx }
func constrain(context.Context, *exec.Cmd) (string, func() error, error) { return "", nil, nil }
