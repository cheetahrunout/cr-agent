//go:build windows

package launch

import (
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// jobProc is a running agent inside a Job Object: ending the launcher (or the console program), or failing the health gate,
// ends the agent and everything it started (the engine runs in a job of its own, nested in this one).
type jobProc struct {
	cmd  *exec.Cmd
	job  windows.Handle
	done chan struct{}
	once sync.Once
}

// StartJob starts an agent binary in a Job Object that ends it when the caller ends. stdin may be nil; the handles given
// are the agent's own (the console program passes its console).
func StartJob(exe string, args []string, stdin, stdout, stderr *os.File) (Proc, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		windows.CloseHandle(job)
		return nil, err
	}
	cmd := exec.Command(exe, args...)
	cmd.Dir = filepath.Dir(exe)
	if stdin != nil {
		cmd.Stdin = stdin
	}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Start(); err != nil {
		windows.CloseHandle(job)
		return nil, err
	}
	if h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid)); err == nil {
		windows.AssignProcessToJobObject(job, h) // best effort: the agent still runs if this fails
		windows.CloseHandle(h)
	}
	p := &jobProc{cmd: cmd, job: job, done: make(chan struct{})}
	go func() {
		cmd.Wait()
		close(p.done)
	}()
	return p, nil
}

func (p *jobProc) Done() <-chan struct{} { return p.done }

func (p *jobProc) ExitCode() int {
	if p.cmd.ProcessState == nil {
		return -1
	}
	return p.cmd.ProcessState.ExitCode()
}

func (p *jobProc) Kill() {
	p.once.Do(func() {
		windows.TerminateJobObject(p.job, 1)
		p.cmd.Process.Kill()
		<-p.done
		windows.CloseHandle(p.job)
	})
}
