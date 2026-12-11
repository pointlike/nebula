//go:build linux

package local

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"nebula/internal/engine"
)

// The scheduler accounts for hard minima. Surplus CPU is a revocable loan
// local to a single agent. Apply reductions before admitting a new process.
type Governor struct {
	root   string
	cpu    int64
	mu     sync.Mutex
	groups []*quota
}
type quota struct {
	path                    string
	min, preferred, current int64
}
type governorKey struct{}

func NewGovernor(root string, cpu int64) (*Governor, error) {
	if root == "" {
		return nil, nil
	}
	controllers, err := os.ReadFile(filepath.Join(root, "cgroup.subtree_control"))
	if err != nil {
		return nil, fmt.Errorf("expected a delegated cgroup v2 directory: %w", err)
	}
	if !slices.Contains(strings.Fields(string(controllers)), "cpu") {
		return nil, errors.New("cgroup v2 root must delegate CPU control to children")
	}
	return &Governor{root: root, cpu: cpu}, nil
}

func (g *Governor) Context(ctx context.Context) context.Context {
	if g == nil {
		return ctx
	}
	return context.WithValue(ctx, governorKey{}, g)
}

func (g *Governor) balance() error {
	extra := g.cpu
	for _, q := range g.groups {
		extra -= q.min
	}
	if extra < 0 {
		return errors.New("CPU allocation exceeds agent capacity")
	}
	for _, shrink := range []bool{true, false} {
		left := extra
		for _, q := range g.groups {
			grant := min(q.preferred-q.min, left)
			left -= grant
			next := q.min + grant
			if q.current == next || (q.current > next) != shrink {
				continue
			}
			// Kernel CFS quota granularity is 1 ms. A longer period
			// represents requests below 10 millicores without rounding up.
			period := int64(100000)
			if next < 10 {
				period = 1000000
			}
			data := []byte(strconv.FormatInt(next*period/1000, 10) + " " + strconv.FormatInt(period, 10))
			if err := os.WriteFile(filepath.Join(q.path, "cpu.max"), data, 0600); err != nil {
				return err
			}
			q.current = next
		}
	}
	return nil
}

func (g *Governor) release(q *quota) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	for i, c := range g.groups {
		if c == q {
			g.groups = append(g.groups[:i], g.groups[i+1:]...)
			break
		}
	}
	return errors.Join(os.Remove(q.path), g.balance())
}

func constrain(ctx context.Context, cmd *exec.Cmd) (string, func() error, error) {
	g, _ := ctx.Value(governorKey{}).(*Governor)
	if g == nil {
		return "", nil, nil
	}
	req := engine.Placement(ctx)
	cpu := req.Resources.CPUMillis
	if cpu == 0 {
		cpu = 1000
	}
	path, err := os.MkdirTemp(g.root, "nebula-")
	if err != nil {
		return "", nil, err
	}
	q := &quota{path: path, min: cpu, preferred: max(cpu, req.PreferredCPUMillis)}
	g.mu.Lock()
	g.groups = append(g.groups, q)
	err = g.balance()
	g.mu.Unlock()
	if err != nil {
		return "", nil, errors.Join(err, g.release(q))
	}
	if n := req.Resources.Memory; n > 0 {
		if err := os.WriteFile(filepath.Join(path, "memory.max"), []byte(strconv.FormatInt(n, 10)), 0600); err != nil {
			return "", nil, errors.Join(err, g.release(q))
		}
	}
	group, err := os.Open(path)
	if err != nil {
		return "", nil, errors.Join(err, g.release(q))
	}
	// clone3 places the child in its cgroup before any user code runs.
	cmd.SysProcAttr.UseCgroupFD = true
	cmd.SysProcAttr.CgroupFD = int(group.Fd())
	return path, func() error {
		group.Close()
		// A build may have left descendants even after its driver returned.
		os.WriteFile(filepath.Join(path, "cgroup.kill"), []byte("1"), 0600)
		return g.release(q)
	}, nil
}
