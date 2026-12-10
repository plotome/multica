//go:build !windows

package processtree

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"syscall"
	"time"
)

const processTreeFinishTimeout = 5 * time.Second

type controller struct{}

func newController(cmd *exec.Cmd) (*controller, error) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	return &controller{}, nil
}

func (*controller) attach(_ *exec.Cmd) error { return nil }

func (c *controller) interrupt(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return os.ErrProcessDone
	}
	if err := signalGroup(cmd.Process.Pid, syscall.SIGTERM); err != nil {
		if groupHasFinished(cmd.Process.Pid, err) {
			return nil
		}
		if errors.Is(err, syscall.EPERM) {
			// A permission result may race group teardown. The shared finish
			// path proves completion within its existing deadline.
			return c.finish(cmd)
		}
		return err
	}
	return nil
}

func (c *controller) stop(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return os.ErrProcessDone
	}
	if err := signalGroup(cmd.Process.Pid, syscall.SIGKILL); err != nil {
		if groupHasFinished(cmd.Process.Pid, err) {
			return nil
		}
		if errors.Is(err, syscall.EPERM) {
			// A permission result may race group teardown. The shared finish
			// path proves completion within its existing deadline.
			return c.finish(cmd)
		}
		return cmd.Process.Kill()
	}
	return nil
}

func (c *controller) finish(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return finishGroup(cmd.Process.Pid, func(negPid int, sig syscall.Signal) error {
		return signalGroup(-negPid, sig)
	})
}

// finishGroup keeps signal delivery and subsequent liveness checks separate.
func finishGroup(pid int, signal func(int, syscall.Signal) error) error {
	if err := signal(-pid, 0); groupHasFinished(pid, err) {
		return nil
	}
	// A normally-exited leader can still leave a descendant holding inherited
	// pipes or repository locks. Kill the remaining group before returning
	// ownership of the repository to another operation.
	signalErr := signal(-pid, syscall.SIGKILL)
	if groupHasFinished(pid, signalErr) {
		return nil
	}
	if signalErr != nil && !errors.Is(signalErr, syscall.EPERM) {
		return signalErr
	}
	// Darwin's signal and process snapshots can observe different teardown
	// phases. EPERM is neither success nor a final failure here: use the
	// existing finish deadline to prove exit, retaining the error if the
	// group stays live. Never return repository ownership on EPERM alone.
	// Keep killing rather than only probing: when group signals are denied,
	// members are found by a /proc scan, and one forked after that scan is
	// only reached by a later pass. SIGKILL is harmless to zombies, and an
	// empty group still answers ESRCH.
	retrySig := syscall.Signal(0)
	if runtime.GOOS == "linux" {
		retrySig = syscall.SIGKILL
	}
	deadline := time.Now().Add(processTreeFinishTimeout)
	var lastErr error
	for time.Now().Before(deadline) {
		lastErr = signal(-pid, retrySig)
		if groupHasFinished(pid, lastErr) {
			return nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := errors.Join(signalErr, lastErr); err != nil {
		return fmt.Errorf("process group %d still active after %s: %w", pid, processTreeFinishTimeout, err)
	}
	return fmt.Errorf("process group %d still active after %s", pid, processTreeFinishTimeout)
}

// EPERM alone is not evidence of completion: a live group may be owned by
// someone else. Darwin also returns it for groups with no live members.
func groupHasFinished(pid int, err error) bool {
	if errors.Is(err, syscall.ESRCH) {
		return true
	}
	if !errors.Is(err, syscall.EPERM) {
		return false
	}
	if groupHasNoLiveMembers(pid) {
		return true
	}
	// The group can disappear between the failed signal and the process
	// snapshot. Only a fresh ESRCH proves that transition; EPERM stays live.
	return errors.Is(signalGroup(pid, 0), syscall.ESRCH)
}

// killGroup sends sig to the process group pgid. Tests replace it to simulate
// a sandbox that refuses process-group signals.
var killGroup = func(pgid int, sig syscall.Signal) error {
	return syscall.Kill(-pgid, sig)
}

// signalGroup sends sig (0 probes for existence) to every member of the
// process group pgid. Some sandboxes, such as OpenShell's seccomp filter, deny
// kill() with a non-positive pid but allow signalling individual processes; on
// that EPERM the members are found in /proc and signalled one by one. It
// returns ESRCH when the group has no members left.
func signalGroup(pgid int, sig syscall.Signal) error {
	err := killGroup(pgid, sig)
	if !errors.Is(err, syscall.EPERM) || runtime.GOOS != "linux" {
		return err
	}
	members, listErr := processGroupMembers(pgid)
	if listErr != nil {
		return err
	}
	if len(members) == 0 {
		return syscall.ESRCH
	}
	signalled := false
	var memberErr error
	for _, pid := range members {
		switch kerr := syscall.Kill(pid, sig); {
		case kerr == nil:
			signalled = true
		case !errors.Is(kerr, syscall.ESRCH):
			memberErr = kerr
		}
	}
	if memberErr != nil {
		return memberErr
	}
	if !signalled {
		return syscall.ESRCH
	}
	return nil
}

// processGroupMembers lists the pids in /proc whose process group is pgid.
func processGroupMembers(pgid int) ([]int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	self := os.Getpid()
	var members []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == self {
			continue
		}
		stat, err := os.ReadFile("/proc/" + entry.Name() + "/stat")
		if err != nil {
			continue
		}
		if group, ok := statProcessGroup(stat); ok && group == pgid {
			members = append(members, pid)
		}
	}
	return members, nil
}

// statProcessGroup parses the pgrp field of /proc/<pid>/stat. The command name
// may contain spaces and parentheses, so fields are counted from its last ')'.
func statProcessGroup(stat []byte) (int, bool) {
	end := bytes.LastIndexByte(stat, ')')
	if end < 0 {
		return 0, false
	}
	// Fields after the name: state ppid pgrp ...
	fields := bytes.Fields(stat[end+1:])
	if len(fields) < 3 {
		return 0, false
	}
	pgrp, err := strconv.Atoi(string(fields[2]))
	return pgrp, err == nil
}

// onlyExitingMembers reports whether a kill(-pgid, ...) error means the group
// still exists but none of its members can take a signal any more. Darwin
// skips members that are exiting or zombies and then returns EPERM rather than
// ESRCH while the group lingers; the group disappears once they are reaped.
func onlyExitingMembers(err error) bool {
	return runtime.GOOS == "darwin" && errors.Is(err, syscall.EPERM)
}

func (*controller) close() {}
