//go:build windows

package supervisor

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// proc is a child started suspended, placed in a Job Object, then resumed (ruling B15). A Strata load has more than one:
// the bridge and Strata's server, in the same job and container; the engine is gone when any of them is.
type proc struct {
	job     windows.Handle
	handle  windows.Handle
	desktop uintptr // the child's own desktop, empty and never shown
	pid     uint32
	out     *os.File // read end of the merged stdout/stderr pipe
	// others are the job's other programs the agent started, which the engine cannot do without (the bridge).
	others    []windows.Handle
	otherPIDs []uint32

	waitOnce sync.Once
	done     chan struct{}
	exitCode uint32
	peak     uint64
}

// engineErrorMode is SEM_FAILCRITICALERRORS | SEM_NOGPFAULTERRORBOX | SEM_NOOPENFILEERRORBOX.
const engineErrorMode = windows.SEM_FAILCRITICALERRORS | windows.SEM_NOGPFAULTERRORBOX | windows.SEM_NOOPENFILEERRORBOX

const (
	jobObjectBasicUIRestrictions = 4    // JobObjectBasicUIRestrictions
	uiRestrictAll                = 0xFF // every JOB_OBJECT_UILIMIT_ flag
)

// spawnOptions controls how the child is started.
type spawnOptions struct {
	Exe        string
	Args       []string
	Dir        string
	Level      Level  // how the child is isolated; there is no level below low integrity
	noUILimits bool   // tests only: the control that shows what the job's UI limits are stopping
	MemLimit   uint64 // job memory cap in bytes, 0 = none
	GPUSelect  string
}

func spawn(o spawnOptions) (*proc, error) {
	return spawnJob(jobOptions{Programs: []program{{Exe: o.Exe, Args: o.Args, Dir: o.Dir}}, Limit: 1, Level: o.Level,
		noUILimits: o.noUILimits, MemLimit: o.MemLimit, GPUSelect: o.GPUSelect})
}

// program is one process the agent starts into an engine's job.
type program struct {
	Exe, Dir string
	Args     []string
	// LockToken gives the process a token it may not change (lockToken), before it runs a single instruction.
	LockToken bool
}

// jobOptions start one engine's job: every program in it, the last being the main one.
type jobOptions struct {
	Programs   []program
	Limit      uint32 // the job's active process limit: 1 for llama-server, 3 for a Strata load (bridge, server, engine)
	Level      Level
	noUILimits bool
	MemLimit   uint64
	GPUSelect  string
	// Env is added to the allowlisted environment, a name given here replacing the allowlist's: what the agent itself
	// built for this start (the folders inside the container), never anything of the host's environment.
	Env []string
}

// spawnJob creates the job, the private desktop and the output pipe, starts every program suspended in the same isolation
// and the same job, locks the token of those that ask for it, and only then resumes them, in order.
func spawnJob(o jobOptions) (*proc, error) {
	if len(o.Programs) == 0 || o.Limit < uint32(len(o.Programs)) {
		return nil, errors.New("a job needs its programs and room for them")
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("CreateJobObject: %w", err)
	}
	ok := false
	defer func() {
		if !ok {
			windows.CloseHandle(job)
		}
	}()
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE |
		windows.JOB_OBJECT_LIMIT_ACTIVE_PROCESS | windows.JOB_OBJECT_LIMIT_DIE_ON_UNHANDLED_EXCEPTION
	info.BasicLimitInformation.ActiveProcessLimit = o.Limit
	if o.MemLimit > 0 {
		info.BasicLimitInformation.LimitFlags |= windows.JOB_OBJECT_LIMIT_JOB_MEMORY
		info.JobMemoryLimit = uintptr(o.MemLimit)
	}
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return nil, fmt.Errorf("SetInformationJobObject: %w", err)
	}
	// Every UI limit there is: no windows of others, no clipboard. Without this the sandbox can read window
	// titles, and its answers leave through the relay. These limits do not stop a copy of the screen (BitBlt
	// from the desktop's DC still works under them, measured), which is why the child also has a desktop of
	// its own below. CUDA needs neither.
	ui := windows.JOBOBJECT_BASIC_UI_RESTRICTIONS{UIRestrictionsClass: uiRestrictAll}
	if o.noUILimits {
		ui.UIRestrictionsClass = 0
	}
	if _, err := windows.SetInformationJobObject(job, jobObjectBasicUIRestrictions,
		uintptr(unsafe.Pointer(&ui)), uint32(unsafe.Sizeof(ui))); err != nil {
		return nil, fmt.Errorf("%w: UI restrictions: %v", ErrSandboxUnavailable, err)
	}

	// Our own pipes: one merged stdout/stderr pipe, stdin from NUL. Only these two handles are
	// inherited (PROC_THREAD_ATTRIBUTE_HANDLE_LIST), never anything else the agent holds.
	var rd, wr windows.Handle
	if err := windows.CreatePipe(&rd, &wr, nil, 64*1024); err != nil {
		return nil, fmt.Errorf("CreatePipe: %w", err)
	}
	if err := windows.SetHandleInformation(wr, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
		windows.CloseHandle(rd)
		windows.CloseHandle(wr)
		return nil, err
	}
	sa := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), InheritHandle: 1}
	nul, err := windows.CreateFile(windows.StringToUTF16Ptr("NUL"), windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, sa, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		windows.CloseHandle(rd)
		windows.CloseHandle(wr)
		return nil, fmt.Errorf("open NUL: %w", err)
	}
	defer windows.CloseHandle(nul)
	defer windows.CloseHandle(wr) // the child holds its own copy
	readEnd := os.NewFile(uintptr(rd), "engine-output")
	defer func() {
		if !ok {
			readEnd.Close()
		}
	}()

	attrs, err := windows.NewProcThreadAttributeList(2)
	if err != nil {
		return nil, err
	}
	defer attrs.Delete()
	inherit := []windows.Handle{nul, wr}
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&inherit[0]),
		uintptr(len(inherit))*unsafe.Sizeof(inherit[0])); err != nil {
		return nil, err
	}
	si := &windows.StartupInfoEx{}
	si.Cb = uint32(unsafe.Sizeof(*si))
	si.Flags = windows.STARTF_USESTDHANDLES
	si.StdInput = nul
	si.StdOutput = wr
	si.StdErr = wr
	si.ProcThreadAttributeList = attrs.List()
	desktop, desktopName, err := privateDesktop()
	if err != nil {
		return nil, fmt.Errorf("%w: desktop: %v", ErrSandboxUnavailable, err)
	}
	defer func() {
		if !ok {
			closeDesktop(desktop)
		}
	}()
	si.Desktop = desktopName

	env := envBlock(mergeEnv(childEnv(o.GPUSelect), o.Env))
	flags := uint32(windows.CREATE_SUSPENDED | windows.CREATE_NO_WINDOW | windows.CREATE_UNICODE_ENVIRONMENT |
		windows.EXTENDED_STARTUPINFO_PRESENT)
	// The child inherits this. Without it, a missing or unreadable DLL puts up a system error box on the
	// host's real desktop, even from a private one, and the process waits there until someone closes it.
	windows.SetErrorMode(engineErrorMode)

	var caps securityCapabilities
	var sid *windows.SID
	switch o.Level {
	case LevelAppContainer:
		if sid, err = engineContainer(); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrSandboxUnavailable, err)
		}
		caps.AppContainerSid = sid // and no capabilities: no network of any kind
		if err := attrs.Update(procThreadAttributeSecurityCapabilities, unsafe.Pointer(&caps), unsafe.Sizeof(caps)); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrSandboxUnavailable, err)
		}
	case LevelLowIntegrity:
	default:
		return nil, fmt.Errorf("unknown isolation level %d", o.Level)
	}
	// Every program is created suspended and put in the job before any of them runs a single instruction.
	var started []windows.ProcessInformation
	defer func() {
		if !ok {
			windows.TerminateJobObject(job, 1)
			for _, pi := range started {
				windows.TerminateProcess(pi.Process, 1)
				windows.CloseHandle(pi.Thread)
				windows.CloseHandle(pi.Process)
			}
		}
	}()
	for _, prog := range o.Programs {
		pi, err := createSuspended(prog, o.Level, sid, flags, &env[0], &si.StartupInfo)
		if err != nil {
			return nil, err
		}
		started = append(started, pi)
		if prog.LockToken {
			if sid == nil {
				return nil, errors.New("a locked token is for the AppContainer only")
			}
			if err := lockToken(pi.Process, sid); err != nil {
				return nil, fmt.Errorf("%w: the token lock: %v", ErrSandboxUnavailable, err)
			}
		}
		if err := windows.AssignProcessToJobObject(job, pi.Process); err != nil {
			return nil, fmt.Errorf("AssignProcessToJobObject: %w", err)
		}
	}
	for _, pi := range started {
		if _, err := windows.ResumeThread(pi.Thread); err != nil {
			return nil, fmt.Errorf("ResumeThread: %w", err)
		}
	}
	ok = true
	main := started[len(started)-1]
	p := &proc{job: job, handle: main.Process, pid: main.ProcessId, out: readEnd, desktop: desktop, done: make(chan struct{})}
	for _, pi := range started {
		windows.CloseHandle(pi.Thread)
		if pi.Process != main.Process {
			p.others, p.otherPIDs = append(p.others, pi.Process), append(p.otherPIDs, pi.ProcessId)
		}
	}
	go p.wait()
	return p, nil
}

// createSuspended creates one program of a job, suspended, at the job's isolation level.
func createSuspended(prog program, level Level, sid *windows.SID, flags uint32, env *uint16, si *windows.StartupInfo) (windows.ProcessInformation, error) {
	var pi windows.ProcessInformation
	exe16, err := windows.UTF16PtrFromString(prog.Exe)
	if err != nil {
		return pi, err
	}
	cmd16, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(append([]string{prog.Exe}, prog.Args...)))
	if err != nil {
		return pi, err
	}
	dir16, err := windows.UTF16PtrFromString(prog.Dir)
	if err != nil {
		return pi, err
	}
	switch level {
	case LevelAppContainer:
		if err := windows.CreateProcess(exe16, cmd16, nil, nil, true, flags, env, dir16, si, &pi); err != nil {
			if tokenError(err) {
				return pi, fmt.Errorf("%w: CreateProcess: %v", ErrSandboxUnavailable, err)
			}
			return pi, fmt.Errorf("CreateProcess: %w", err)
		}
	case LevelLowIntegrity:
		tok, err := lowIntegrityToken()
		if err != nil {
			return pi, fmt.Errorf("%w: low integrity: %v", ErrSandboxUnavailable, err)
		}
		err = windows.CreateProcessAsUser(tok, exe16, cmd16, nil, nil, true, flags, env, dir16, si, &pi)
		tok.Close()
		if err != nil {
			if tokenError(err) {
				return pi, fmt.Errorf("%w: low integrity: CreateProcessAsUser: %v", ErrSandboxUnavailable, err)
			}
			return pi, fmt.Errorf("CreateProcessAsUser: %w", err)
		}
	}
	return pi, nil
}

// lockToken is the one change the agent makes to how Strata runs (docs/strata-spike.md, section D4): it replaces the DACL
// of a suspended child's primary token so that the user and the container may query, duplicate and assign it, but not
// adjust its default DACL, owner, groups or privileges; SYSTEM keeps everything. Strata's server begins with
// adopt_user_defaults, which rewrites the token's default DACL to the user, SYSTEM and Administrators; in an AppContainer that
// leaves out the container itself, and every object the server makes afterwards, the pipe to its engine first, is closed to
// it. With the lock that call fails, which its code allows, and nothing else changes. No Strata file is touched.
func lockToken(process windows.Handle, container *windows.SID) error {
	var tok windows.Token
	if err := windows.OpenProcessToken(process, windows.READ_CONTROL|windows.WRITE_DAC|windows.TOKEN_QUERY, &tok); err != nil {
		return fmt.Errorf("OpenProcessToken: %w", err)
	}
	defer tok.Close()
	user, err := tok.GetTokenUser()
	if err != nil {
		return err
	}
	// 0x2001F = READ_CONTROL | TOKEN_QUERY_SOURCE | TOKEN_QUERY | TOKEN_IMPERSONATE | TOKEN_DUPLICATE | TOKEN_ASSIGN_PRIMARY:
	// no TOKEN_ADJUST_DEFAULT, TOKEN_ADJUST_GROUPS, TOKEN_ADJUST_PRIVILEGES, TOKEN_ADJUST_SESSIONID or WRITE_DAC.
	sd, err := windows.SecurityDescriptorFromString("D:(A;;0x2001F;;;" + user.User.Sid.String() + ")(A;;0x2001F;;;" + container.String() + ")(A;;GA;;;SY)")
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetSecurityInfo(windows.Handle(tok), windows.SE_KERNEL_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}

// mergeEnv adds extra to env, a name in extra replacing the same name in env (names compare without case).
func mergeEnv(env, extra []string) []string {
	if len(extra) == 0 {
		return env
	}
	set := map[string]bool{}
	for _, kv := range extra {
		name, _, _ := strings.Cut(kv, "=")
		set[strings.ToUpper(name)] = true
	}
	out := make([]string, 0, len(env)+len(extra))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if !set[strings.ToUpper(name)] {
			out = append(out, kv)
		}
	}
	out = append(out, extra...)
	sort.Slice(out, func(i, j int) bool { return strings.ToUpper(out[i]) < strings.ToUpper(out[j]) })
	return out
}

func (p *proc) wait() {
	if len(p.others) == 0 {
		windows.WaitForSingleObject(p.handle, windows.INFINITE)
	} else {
		windows.WaitForMultipleObjects(append([]windows.Handle{p.handle}, p.others...), false, windows.INFINITE)
	}
	var code uint32
	windows.GetExitCodeProcess(p.handle, &code)
	if code == 259 { // STILL_ACTIVE: another program of the job ended first
		for _, h := range p.others {
			if windows.GetExitCodeProcess(h, &code); code != 259 {
				break
			}
		}
	}
	p.exitCode = code
	close(p.done)
}

// OtherPIDs are the job's other programs the agent started (the bridge of a Strata load).
func (p *proc) OtherPIDs() []uint32 { return append([]uint32(nil), p.otherPIDs...) }

// JobPIDs lists every process in the job now, those the programs started included.
func (p *proc) JobPIDs() []uint32 {
	type list struct {
		Assigned, InList uint32
		IDs              [64]uintptr
	}
	var l list
	if err := windows.QueryInformationJobObject(p.job, windows.JobObjectBasicProcessIdList, uintptr(unsafe.Pointer(&l)), uint32(unsafe.Sizeof(l)), nil); err != nil {
		return nil
	}
	out := make([]uint32, 0, l.InList)
	for i := uint32(0); i < l.InList && i < 64; i++ {
		out = append(out, uint32(l.IDs[i]))
	}
	return out
}

// PID is the child's process id.
func (p *proc) PID() uint32 { return p.pid }

// Done is closed when the child exits.
func (p *proc) Done() <-chan struct{} { return p.done }

// ExitCode is valid after Done.
func (p *proc) ExitCode() uint32 { return p.exitCode }

// Kill terminates everything in the job and releases the handles.
func (p *proc) Kill() {
	windows.TerminateJobObject(p.job, 1)
	<-p.done
	p.waitOnce.Do(func() {
		p.peak = p.jobPeak() // the job remembers its peak after the process is gone, until the handle closes
		windows.CloseHandle(p.handle)
		for _, h := range p.others {
			windows.CloseHandle(h)
		}
		windows.CloseHandle(p.job) // KILL_ON_JOB_CLOSE: also the safety net if TerminateJobObject failed
		closeDesktop(p.desktop)
	})
}

// jobPeak is the most memory the job ever had committed, the figure the job memory cap is held against.
func (p *proc) jobPeak() uint64 {
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	if err := windows.QueryInformationJobObject(p.job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil); err != nil {
		return 0
	}
	return uint64(info.PeakJobMemoryUsed)
}

// PeakMemory is the job's peak committed memory in bytes: live while the engine runs, final after Kill.
func (p *proc) PeakMemory() uint64 {
	select {
	case <-p.done:
		if p.peak != 0 {
			return p.peak
		}
	default:
	}
	return p.jobPeak()
}

// tokenError tells a failure of the sandbox's token from any other: the process was not created because
// of what the token is or may do, not because of the file, its arguments or the model.
func tokenError(err error) bool {
	for _, code := range []windows.Errno{
		windows.ERROR_PRIVILEGE_NOT_HELD, windows.ERROR_NO_TOKEN, windows.ERROR_BAD_TOKEN_TYPE,
		windows.ERROR_TOKEN_ALREADY_IN_USE, windows.ERROR_BAD_IMPERSONATION_LEVEL, windows.ERROR_INVALID_OWNER,
		windows.Errno(1367), // ERROR_NO_SUCH_LOGON_SESSION
		windows.Errno(1385), // ERROR_LOGON_TYPE_NOT_GRANTED
	} {
		if errors.Is(err, code) {
			return true
		}
	}
	return false
}

// lowIntegrityToken duplicates our primary token and lowers it to the low mandatory level (S-1-16-4096).
func lowIntegrityToken() (windows.Token, error) {
	var cur windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(),
		windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY|windows.TOKEN_ADJUST_DEFAULT|windows.TOKEN_ASSIGN_PRIMARY, &cur); err != nil {
		return 0, err
	}
	defer cur.Close()
	var dup windows.Token
	if err := windows.DuplicateTokenEx(cur, windows.MAXIMUM_ALLOWED, nil, windows.SecurityImpersonation, windows.TokenPrimary, &dup); err != nil {
		return 0, err
	}
	sid, err := windows.CreateWellKnownSid(windows.WinLowLabelSid)
	if err != nil {
		dup.Close()
		return 0, err
	}
	tml := windows.Tokenmandatorylabel{Label: windows.SIDAndAttributes{Sid: sid, Attributes: windows.SE_GROUP_INTEGRITY}}
	if err := windows.SetTokenInformation(dup, windows.TokenIntegrityLevel, (*byte)(unsafe.Pointer(&tml)), tml.Size()); err != nil {
		dup.Close()
		return 0, err
	}
	return dup, nil
}

// engineEnvAllow is everything the engine's environment may hold, by name, upper case. It is a list
// of what Windows and the CUDA runtime need, so nothing else on the PC reaches the engine: not a token
// (HF_TOKEN), not llama-server's own LLAMA_ARG_* flags, not GGML_BACKEND_PATH or CUDA_INJECTION64_PATH,
// which load a DLL of someone's choosing.
var engineEnvAllow = map[string]bool{
	"SYSTEMROOT": true, "SYSTEMDRIVE": true, "WINDIR": true, "OS": true, "COMSPEC": true,
	"TEMP": true, "TMP": true, "USERPROFILE": true, "USERNAME": true, "HOMEDRIVE": true, "HOMEPATH": true,
	"LOCALAPPDATA": true, "APPDATA": true, "PROGRAMDATA": true, "ALLUSERSPROFILE": true, "PUBLIC": true,
	"PROGRAMFILES": true, "PROGRAMFILES(X86)": true, "PROGRAMW6432": true,
	"COMMONPROGRAMFILES": true, "COMMONPROGRAMFILES(X86)": true, "COMMONPROGRAMW6432": true,
	"NUMBER_OF_PROCESSORS": true, "PROCESSOR_ARCHITECTURE": true, "PROCESSOR_IDENTIFIER": true,
	"PROCESSOR_LEVEL": true, "PROCESSOR_REVISION": true, "COMPUTERNAME": true,
	"CUDA_DEVICE_ORDER": true, "CUDA_CACHE_PATH": true, "CUDA_CACHE_MAXSIZE": true, "CUDA_CACHE_DISABLE": true,
}

// childEnv builds the engine's environment from the allowlist. PATH is fixed to the system folders:
// the engine's own DLLs are found beside it, and the CUDA driver is in System32. gpuSelect "0".."7"
// limits the engine to that GPU, whatever the variables said before. The index is nvidia-smi's, which
// counts by PCI bus; CUDA counts the fastest card first unless told otherwise, so on a PC with two
// different cards the index alone could name the other one. CUDA_DEVICE_ORDER=PCI_BUS_ID makes the
// card the host picked the card CUDA uses.
func childEnv(gpuSelect string) []string {
	selected := len(gpuSelect) == 1 && gpuSelect[0] >= '0' && gpuSelect[0] <= '7'
	var env []string
	for _, kv := range os.Environ() {
		name, _, ok := strings.Cut(kv, "=")
		name = strings.ToUpper(name)
		if ok && engineEnvAllow[name] && !(selected && name == "CUDA_DEVICE_ORDER") {
			env = append(env, kv)
		}
	}
	if sys, err := windows.GetSystemDirectory(); err == nil {
		env = append(env, "PATH="+sys+";"+filepath.Dir(sys))
	}
	if selected {
		env = append(env, "CUDA_DEVICE_ORDER=PCI_BUS_ID", "CUDA_VISIBLE_DEVICES="+gpuSelect)
	}
	sort.Slice(env, func(i, j int) bool { return strings.ToUpper(env[i]) < strings.ToUpper(env[j]) })
	return env
}

func envBlock(env []string) []uint16 {
	var b []uint16
	for _, kv := range env {
		if strings.IndexByte(kv, 0) >= 0 {
			continue
		}
		u, _ := windows.UTF16FromString(kv) // includes the terminating NUL
		b = append(b, u...)
	}
	if len(b) == 0 {
		b = append(b, 0)
	}
	return append(b, 0)
}

var (
	modIphlpapi             = windows.NewLazySystemDLL("iphlpapi.dll")
	procGetExtendedTcpTable = modIphlpapi.NewProc("GetExtendedTcpTable")
)

// portOwner returns the PID listening on 127.0.0.1:port (IPv4), per B15's post-health check.
func portOwner(port int) (uint32, error) {
	const tcpTableOwnerPIDListener = 3
	size := uint32(16 * 1024)
	for tries := 0; tries < 4; tries++ {
		buf := make([]byte, size)
		r, _, _ := procGetExtendedTcpTable.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), 0,
			windows.AF_INET, tcpTableOwnerPIDListener, 0)
		if r == uintptr(windows.ERROR_INSUFFICIENT_BUFFER) {
			continue
		}
		if r != 0 {
			return 0, fmt.Errorf("GetExtendedTcpTable: %d", r)
		}
		n := *(*uint32)(unsafe.Pointer(&buf[0]))
		type row struct{ State, LocalAddr, LocalPort, RemoteAddr, RemotePort, PID uint32 }
		rows := unsafe.Slice((*row)(unsafe.Pointer(&buf[4])), n)
		for _, rw := range rows {
			p := int(rw.LocalPort&0xff)<<8 | int(rw.LocalPort>>8&0xff)
			if p == port {
				return rw.PID, nil
			}
		}
		return 0, errors.New("no listener on the port")
	}
	return 0, errors.New("GetExtendedTcpTable: buffer kept growing")
}

// Integrity reports the child's mandatory integrity level ("low", "medium", "high", ...).
func (p *proc) Integrity() string {
	var tok windows.Token
	if err := windows.OpenProcessToken(p.handle, windows.TOKEN_QUERY, &tok); err != nil {
		return "unknown"
	}
	defer tok.Close()
	var n uint32
	windows.GetTokenInformation(tok, windows.TokenIntegrityLevel, nil, 0, &n)
	if n == 0 {
		return "unknown"
	}
	buf := make([]byte, n)
	if err := windows.GetTokenInformation(tok, windows.TokenIntegrityLevel, &buf[0], n, &n); err != nil {
		return "unknown"
	}
	tml := (*windows.Tokenmandatorylabel)(unsafe.Pointer(&buf[0]))
	sid := tml.Label.Sid
	rid := sid.SubAuthority(uint32(sid.SubAuthorityCount()) - 1)
	switch {
	case rid < 0x1000:
		return "untrusted"
	case rid < 0x2000:
		return "low"
	case rid < 0x3000:
		return "medium"
	case rid < 0x4000:
		return "high"
	default:
		return "system"
	}
}
