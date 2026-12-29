package proc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

const defaultGraceTimeout = 3 * time.Second

// Group manages a child process and its entire Unix process group so that
// stopping or canceling always cleans up descendants without leaving orphans.
type Group struct {
	cmd  *exec.Cmd
	pgid int
	done chan struct{}

	stopMu  sync.Mutex
	mu      sync.Mutex
	err     error
	cleaned bool
}

// StartGroup launches name with args in its own Unix process group (Setpgid: true).
// If ctx is canceled while the process is running, the entire process group is stopped.
func StartGroup(ctx context.Context, name string, args []string, env []string, out, errW io.Writer) (*Group, error) {
	if name == "" {
		return nil, errors.New("proc: command name is empty")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	cmd := exec.Command(name, args...)
	if env != nil {
		cmd.Env = env
	}
	cmd.Stdout = out
	cmd.Stderr = errW
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("proc: start %s: %w", name, err)
	}

	g := &Group{
		cmd:  cmd,
		pgid: cmd.Process.Pid,
		done: make(chan struct{}),
	}

	go func() {
		waitErr := cmd.Wait()
		g.mu.Lock()
		g.err = waitErr
		g.mu.Unlock()
		close(g.done)
	}()

	if ctx.Done() != nil {
		go func() {
			select {
			case <-ctx.Done():
				_ = g.Stop(context.Background())
			case <-g.done:
			}
		}()
	}

	return g, nil
}

// PID returns the leader PID (also the process group ID).
func (g *Group) PID() int {
	if g == nil {
		return 0
	}
	return g.pgid
}

// Done returns a channel that closes once the leader process has exited and been reaped.
func (g *Group) Done() <-chan struct{} {
	return g.done
}

// Err returns the exit error of the process once Done is closed, or nil if still running or exited 0.
func (g *Group) Err() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.err
}

// Wait blocks until the process exits and returns its exit error.
func (g *Group) Wait() error {
	<-g.done
	return g.Err()
}

// Stop terminates the entire process group by sending SIGTERM to -pgid,
// waiting up to ctx's deadline or the default grace timeout, and escalating
// to SIGKILL on -pgid if any process in the group survives.
func (g *Group) Stop(ctx context.Context) error {
	if g == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	g.stopMu.Lock()
	defer g.stopMu.Unlock()

	g.mu.Lock()
	if g.cleaned {
		g.mu.Unlock()
		return nil
	}
	g.mu.Unlock()

	if ctx.Err() == nil {
		if err := signalGroup(g.pgid, syscall.SIGTERM); err != nil && errors.Is(err, syscall.ESRCH) {
			<-g.done
			g.markCleaned()
			return nil
		}

		grace := defaultGraceTimeout
		if deadline, ok := ctx.Deadline(); ok {
			if rem := time.Until(deadline); rem < grace {
				grace = rem
			}
		}
		if grace < 0 {
			grace = 0
		}

		if g.waitGroupGone(ctx, grace) {
			g.markCleaned()
			return nil
		}
	}

	// Escalate to SIGKILL on the whole process group.
	_ = signalGroup(g.pgid, syscall.SIGKILL)

	killCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if g.waitGroupGone(killCtx, 2*time.Second) {
		g.markCleaned()
		return nil
	}

	if ctx.Err() != nil {
		return ctx.Err()
	}
	return fmt.Errorf("proc: process group %d did not exit after SIGKILL", g.pgid)
}

func (g *Group) markCleaned() {
	g.mu.Lock()
	g.cleaned = true
	g.mu.Unlock()
}

func (g *Group) waitGroupGone(ctx context.Context, timeout time.Duration) bool {
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case <-g.done:
	case <-timer.C:
		return false
	case <-ctx.Done():
		return false
	}

	if groupGone(g.pgid) {
		return true
	}

	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if groupGone(g.pgid) {
				return true
			}
		case <-timer.C:
			return groupGone(g.pgid)
		case <-ctx.Done():
			return groupGone(g.pgid)
		}
	}
}

func signalGroup(pgid int, sig syscall.Signal) error {
	if pgid <= 0 {
		return syscall.ESRCH
	}
	return syscall.Kill(-pgid, sig)
}

func groupGone(pgid int) bool {
	return errors.Is(signalGroup(pgid, 0), syscall.ESRCH)
}
