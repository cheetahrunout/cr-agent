//go:build !windows

package launch

import (
	"os"
	"os/exec"
	"path/filepath"
)

type plainProc struct {
	cmd  *exec.Cmd
	done chan struct{}
}

// StartJob starts an agent binary with the handles given (no Job Object outside Windows).
func StartJob(exe string, args []string, stdin, stdout, stderr *os.File) (Proc, error) {
	cmd := exec.Command(exe, args...)
	cmd.Dir = filepath.Dir(exe)
	if stdin != nil {
		cmd.Stdin = stdin
	}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &plainProc{cmd: cmd, done: make(chan struct{})}
	go func() {
		cmd.Wait()
		close(p.done)
	}()
	return p, nil
}

func (p *plainProc) Done() <-chan struct{} { return p.done }

func (p *plainProc) ExitCode() int {
	if p.cmd.ProcessState == nil {
		return -1
	}
	return p.cmd.ProcessState.ExitCode()
}

func (p *plainProc) Kill() {
	p.cmd.Process.Kill()
	<-p.done
}
