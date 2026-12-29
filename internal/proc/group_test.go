package proc

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func readChildPID(t *testing.T, r io.Reader) int {
	t.Helper()
	pidCh := make(chan int, 1)
	errCh := make(chan error, 1)
	go func() {
		br := bufio.NewReader(r)
		line, err := br.ReadString('\n')
		if err != nil {
			errCh <- err
			return
		}
		pid, err := strconv.Atoi(strings.TrimSpace(line))
		if err != nil {
			errCh <- err
			return
		}
		pidCh <- pid
		_, _ = io.Copy(io.Discard, br)
	}()

	select {
	case pid := <-pidCh:
		return pid
	case err := <-errCh:
		t.Fatalf("failed to read child PID: %v", err)
		return 0
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for child PID")
		return 0
	}
}

func TestProcessGroupKillsChildren(t *testing.T) {
	pr, pw := io.Pipe()
	defer pr.Close()

	g, err := StartGroup(context.Background(), "sh", []string{"-c", "sleep 60 & echo $!; wait"}, nil, pw, io.Discard)
	if err != nil {
		pw.Close()
		t.Fatalf("StartGroup failed: %v", err)
	}
	defer func() {
		_ = g.Stop(context.Background())
		pw.Close()
	}()

	childPID := readChildPID(t, pr)
	if childPID <= 0 {
		t.Fatalf("invalid child PID: %d", childPID)
	}
	if err := syscall.Kill(childPID, 0); err != nil {
		t.Fatalf("expected child PID %d to be alive before Stop, got: %v", childPID, err)
	}

	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := g.Stop(stopCtx); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	_ = pw.Close()

	if err := syscall.Kill(childPID, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("expected ESRCH for child PID %d after Stop, got: %v", childPID, err)
	}

	// Second Stop call must be idempotent.
	if err := g.Stop(context.Background()); err != nil {
		t.Fatalf("second Stop failed: %v", err)
	}
}

func TestProcessGroupEscalatesToSIGKILL(t *testing.T) {
	pr, pw := io.Pipe()
	defer pr.Close()

	// Ignore SIGTERM so Stop must escalate to SIGKILL once the deadline expires.
	script := "trap '' TERM; (trap '' TERM; exec sleep 60) & echo $!; wait"
	g, err := StartGroup(context.Background(), "sh", []string{"-c", script}, nil, pw, io.Discard)
	if err != nil {
		pw.Close()
		t.Fatalf("StartGroup failed: %v", err)
	}
	defer func() {
		_ = g.Stop(context.Background())
		pw.Close()
	}()

	childPID := readChildPID(t, pr)
	if err := syscall.Kill(childPID, 0); err != nil {
		t.Fatalf("expected stubborn child %d alive before Stop, got: %v", childPID, err)
	}

	stopCtx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if err := g.Stop(stopCtx); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	_ = pw.Close()

	if err := syscall.Kill(childPID, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("expected ESRCH for stubborn child %d after SIGKILL escalation, got: %v", childPID, err)
	}
}

func TestStartGroupNormalExitAndCancel(t *testing.T) {
	var out bytes.Buffer
	g, err := StartGroup(context.Background(), "sh", []string{"-c", "echo ok"}, nil, &out, io.Discard)
	if err != nil {
		t.Fatalf("StartGroup failed: %v", err)
	}
	if err := g.Wait(); err != nil {
		t.Fatalf("Wait returned error: %v", err)
	}
	select {
	case <-g.Done():
	default:
		t.Fatal("expected Done channel to be closed after Wait")
	}
	if g.Err() != nil {
		t.Fatalf("expected nil Err, got: %v", g.Err())
	}
	if strings.TrimSpace(out.String()) != "ok" {
		t.Fatalf("unexpected output: %q", out.String())
	}

	// Verify parent context cancellation terminates the process group.
	pr, pw := io.Pipe()
	defer pr.Close()

	ctx, cancel := context.WithCancel(context.Background())
	g2, err := StartGroup(ctx, "sh", []string{"-c", "sleep 60 & echo $!; wait"}, nil, pw, io.Discard)
	if err != nil {
		cancel()
		pw.Close()
		t.Fatalf("StartGroup failed: %v", err)
	}

	childPID := readChildPID(t, pr)
	cancel()

	select {
	case <-g2.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for canceled process group to exit")
	}
	_ = pw.Close()

	// Allow brief reap window after leader exit.
	deadline := time.Now().Add(2 * time.Second)
	for {
		err := syscall.Kill(childPID, 0)
		if errors.Is(err, syscall.ESRCH) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected ESRCH for child PID %d after context cancel, got: %v", childPID, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
