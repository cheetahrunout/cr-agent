//go:build windows

package main

// The console of the window cragent was typed in (issue #7). A release build of the agent is a windows-GUI program, which
// Windows starts without a console, and to which it passes no console handle; the console program bin\cragent.exe starts
// it with --console, and the agent joins that console here. Its standard handles are then the console's, unless the
// console program passed others (its output redirected to a file). Go's own console handler, set up before the agent had a
// console, does not survive the joining (found with a pseudoconsole, as Windows Terminal runs programs: Ctrl+C ended the
// agent without its handler, and closing the window left it running), so the agent sets up its own here: Ctrl+C and the
// window's close reach consoleSignals, and a close waits for the agent's shutdown within Windows' few seconds.

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/cheetahrunout/cr-agent/internal/layout"
)

var (
	kernel32                     = windows.NewLazySystemDLL("kernel32.dll")
	user32                       = windows.NewLazySystemDLL("user32.dll")
	procAttachConsole            = kernel32.NewProc("AttachConsole")
	procSetCtrlHandler           = kernel32.NewProc("SetConsoleCtrlHandler")
	procReadConsoleInput         = kernel32.NewProc("ReadConsoleInputW")
	procFindWindowEx             = user32.NewProc("FindWindowExW")
	procGetWindowThreadProcessId = user32.NewProc("GetWindowThreadProcessId")
	procPostMessage              = user32.NewProc("PostMessageW")
)

// attachConsole joins the console of the program that started this one. A debug build is a console program and has it
// already. The handles the console program passed (its console, or a file its output was redirected to) stay this
// program's own; one that is missing gets the console's.
func attachConsole() {
	procAttachConsole.Call(uintptr(^uint32(0))) // ATTACH_PARENT_PROCESS; fails harmlessly when attached already
	procSetCtrlHandler.Call(0, 0)               // Ctrl+C is processed: a windows-GUI program starts with it ignored
	procSetCtrlHandler.Call(ctrlCallback, 1)
	fix := func(f **os.File, name string, flag int, std uint32) {
		if *f != nil {
			if t, err := windows.GetFileType(windows.Handle((*f).Fd())); err == nil && t != windows.FILE_TYPE_UNKNOWN {
				return
			}
		}
		c, err := os.OpenFile(name, flag, 0)
		if err != nil {
			return
		}
		windows.SetStdHandle(std, windows.Handle(c.Fd()))
		*f = c
	}
	fix(&os.Stdin, "CONIN$", os.O_RDWR, windows.STD_INPUT_HANDLE)
	fix(&os.Stdout, "CONOUT$", os.O_RDWR, windows.STD_OUTPUT_HANDLE)
	fix(&os.Stderr, "CONOUT$", os.O_RDWR, windows.STD_ERROR_HANDLE)
}

// ctrlEvents carries the console's Ctrl+C (os.Interrupt) and its close, sign-out or shutdown (SIGTERM).
var ctrlEvents = make(chan os.Signal, 4)

// ctrlCallback is the agent's console handler. For a close it returns only when the agent has ended (os.Exit) or Windows
// ends it: returning earlier would let Windows end it at once.
var ctrlCallback = windows.NewCallback(func(event uint32) uintptr {
	var s os.Signal
	switch event {
	case windows.CTRL_C_EVENT, windows.CTRL_BREAK_EVENT:
		s = os.Interrupt
	case windows.CTRL_CLOSE_EVENT, windows.CTRL_LOGOFF_EVENT, windows.CTRL_SHUTDOWN_EVENT:
		s = syscall.SIGTERM
	default:
		return 0
	}
	select {
	case ctrlEvents <- s:
	default:
	}
	if s == syscall.SIGTERM {
		time.Sleep(time.Minute)
	}
	return 1
})

// consoleSignals delivers the joined console's Ctrl+C and close.
func consoleSignals() <-chan os.Signal { return ctrlEvents }

// isConsole reports whether f is a console (not a file or a pipe).
func isConsole(f *os.File) bool {
	var mode uint32
	return f != nil && windows.GetConsoleMode(windows.Handle(f.Fd()), &mode) == nil
}

// inputRecord is INPUT_RECORD holding a KEY_EVENT_RECORD.
type inputRecord struct {
	EventType       uint16
	_               uint16
	KeyDown         int32
	RepeatCount     uint16
	VirtualKeyCode  uint16
	VirtualScanCode uint16
	Char            uint16
	ControlKeyState uint32
}

// consoleKeys delivers the characters typed in the console, or nil when stdin is no console. Ctrl+C is not among them: the
// console turns it into the signal.
func consoleKeys() <-chan rune {
	if !isConsole(os.Stdin) {
		return nil
	}
	h := windows.Handle(os.Stdin.Fd())
	ch := make(chan rune, 16)
	go func() {
		defer close(ch)
		var rec inputRecord
		var n uint32
		for {
			r, _, _ := procReadConsoleInput.Call(uintptr(h), uintptr(unsafe.Pointer(&rec)), 1, uintptr(unsafe.Pointer(&n)))
			if r == 0 {
				return
			}
			if n == 1 && rec.EventType == 1 && rec.KeyDown != 0 && rec.Char != 0 {
				ch <- rune(rec.Char)
			}
		}
	}()
	return ch
}

// readSecret reads a line from the console without showing it. Ctrl+C gives the console its echo back before the program
// ends.
func readSecret(prompt string) (string, error) {
	h := windows.Handle(os.Stdin.Fd())
	var mode uint32
	if err := windows.GetConsoleMode(h, &mode); err != nil {
		return "", errors.New("no console to type the token in")
	}
	fmt.Fprint(os.Stderr, prompt)
	windows.SetConsoleMode(h, (mode|windows.ENABLE_LINE_INPUT|windows.ENABLE_PROCESSED_INPUT)&^windows.ENABLE_ECHO_INPUT)
	defer windows.SetConsoleMode(h, mode)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	defer signal.Stop(sig)
	go func() {
		if s, ok := <-consoleSignals(); ok {
			sig <- s
		}
	}()
	type result struct {
		line string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		line, err := bufio.NewReader(io.LimitReader(os.Stdin, 4096)).ReadString('\n')
		done <- result{line, err}
	}()
	select {
	case r := <-done:
		fmt.Fprintln(os.Stderr)
		if r.err != nil && !errors.Is(r.err, io.EOF) {
			return "", r.err
		}
		return strings.TrimSpace(r.line), nil
	case <-sig:
		windows.SetConsoleMode(h, mode)
		fmt.Fprintln(os.Stderr)
		return "", errors.New("cancelled; nothing was changed")
	}
}

// closeTrayWindow asks an agent of this install that has no control pipe (a version before 0.2.11) to quit, as the
// installer does: its own window class is sent WM_CLOSE, which is the tray's Quit. Nothing is ended by name, and only a
// window whose program is an agent in this install's versions folder is asked: another install's agent is left alone.
func closeTrayWindow(root string) bool {
	if root == "" {
		return false
	}
	class, _ := windows.UTF16PtrFromString("CRAgentTray")
	prefix := strings.ToLower(filepath.Join(root, "versions")) + string(filepath.Separator)
	asked := false
	var hwnd uintptr
	for {
		hwnd, _, _ = procFindWindowEx.Call(0, hwnd, uintptr(unsafe.Pointer(class)), 0)
		if hwnd == 0 {
			return asked
		}
		var pid uint32
		procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
		if exe, err := processImage(pid); err == nil && strings.HasPrefix(strings.ToLower(exe), prefix) {
			r, _, _ := procPostMessage.Call(hwnd, 0x0010, 0, 0) // WM_CLOSE
			asked = asked || r != 0
		}
	}
}

// processImage is the full path of a process's program.
func processImage(pid uint32) (string, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &n); err != nil {
		return "", err
	}
	return windows.UTF16ToString(buf[:n]), nil
}

// runKey is where Windows looks for programs to start at sign-in, for this user only; the installer's autostart writes the
// same value.
const (
	runKey   = `Software\Microsoft\Windows\CurrentVersion\Run`
	runValue = "CRAgent"
)

// autostart is cragent --autostart on|off: the tray agent (its launcher) at sign-in, as the installer's option sets it.
func autostart(root string, managed, on bool) int {
	if !managed {
		fmt.Println("This copy of CR Agent was not installed by the installer: there is no launcher to start at sign-in.")
		return 1
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		fmt.Println("The sign-in setting could not be opened:", err)
		return 1
	}
	defer k.Close()
	if on {
		if err := k.SetStringValue(runValue, `"`+layout.LauncherExe(root)+`"`); err != nil {
			fmt.Println("The sign-in setting could not be saved:", err)
			return 1
		}
		fmt.Println("CR Agent now starts in the tray when you sign in to Windows.")
		return 0
	}
	if err := k.DeleteValue(runValue); err != nil && !errors.Is(err, registry.ErrNotExist) {
		fmt.Println("The sign-in setting could not be removed:", err)
		return 1
	}
	fmt.Println("CR Agent no longer starts when you sign in. Start it from the Start menu, or with cragent in a terminal.")
	return 0
}
