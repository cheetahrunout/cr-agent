//go:build linux

package container

// The image's first steps as root (protocol 1.3 draft, section 4; changes ruling B86). The image starts as root so that a
// plain folder, which Docker makes owned by root, works as the state volume without a user: line. Before anything else
// runs, the agent gives its own folders to the services' user when root owns them, then drops to that user for good: every
// group but its own gone, every capability cleared (the bounding and ambient sets too, as far as the container allows), and
// no_new_privs set, on every thread. Nothing runs as root after that. Only fixed paths are touched, never one from the hub,
// the host's compose file or the environment.

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// ServiceUID is the one user of both services (the image's user cr, uid and gid 65532).
const ServiceUID = 65532

// owned are the folders given to the services' user when root owns them: the agent's state (a plain folder on the host),
// the sockets the agent shares with the engine service, and the model folder of a full host. The first two are walked,
// so state left by an earlier run as root (a compose file with user: "0") is the agent's again; of the model folder only
// the folder itself, so the agent can add models to a folder Docker made, and the host's own files stay as they are.
var owned = []struct {
	path string
	walk bool
}{{"/data", true}, {"/run/cr", true}, {"/models", false}}

// walk bounds: a state folder holds a few dozen files.
const (
	maxDepth   = 16
	maxEntries = 100000
)

// DropRoot runs the first steps when the process starts as root, and does nothing otherwise (a compose file that sets
// user: itself, or a command run in the container as the services' user). It returns what it changed, for the log once
// the log exists; an error means the process must not go on.
func DropRoot() (changed []string, err error) {
	if os.Getuid() != 0 && os.Geteuid() != 0 {
		return nil, nil
	}
	for _, o := range owned {
		n, err := GiveToService(o.path, o.walk, ServiceUID, ServiceUID)
		switch {
		case err != nil:
			changed = append(changed, fmt.Sprintf("%s: left as it is (%v)", o.path, err))
		case n > 0:
			changed = append(changed, fmt.Sprintf("%s: %d entries owned by root given to %d", o.path, n, ServiceUID))
		}
	}
	if err := Drop(ServiceUID, ServiceUID); err != nil {
		return changed, err
	}
	if os.Getenv("HOME") == "/root" {
		os.Setenv("HOME", "/nonexistent") // the services' user's home in the image; root's is not its to write
	}
	return changed, Verify(ServiceUID, ServiceUID)
}

// GiveToService gives dir (and, with walk, what it holds) to uid:gid where root owns it, and counts what it changed. It
// never follows a link: every step is made relative to a folder opened without following one, so a link put in the folder,
// or a folder swapped for one meanwhile, cannot point it elsewhere. It stays on the folder's own file system, and leaves a
// file with more than one link alone (a hard link could name a file outside the folder). A missing folder is no error.
func GiveToService(dir string, walk bool, uid, gid int) (int, error) {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return 0, err
	}
	n := 0
	if st.Uid == 0 {
		if err := unix.Fchown(fd, uid, gid); err != nil {
			return 0, err
		}
		n++
	}
	if !walk {
		return n, nil
	}
	budget := maxEntries
	m, err := giveUnder(fd, st.Dev, uid, gid, 0, &budget)
	return n + m, err
}

func giveUnder(dirfd int, dev uint64, uid, gid, depth int, budget *int) (int, error) {
	if depth >= maxDepth {
		return 0, nil
	}
	dup, err := unix.Dup(dirfd)
	if err != nil {
		return 0, err
	}
	f := os.NewFile(uintptr(dup), "")
	names, err := f.Readdirnames(-1)
	f.Close()
	if err != nil {
		return 0, err
	}
	n := 0
	for _, name := range names {
		if *budget--; *budget < 0 {
			return n, errors.New("too many entries")
		}
		var st unix.Stat_t
		if err := unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			continue
		}
		kind := st.Mode & unix.S_IFMT
		if st.Dev != dev || kind == unix.S_IFLNK || (kind == unix.S_IFREG && st.Nlink > 1) {
			continue
		}
		if st.Uid == 0 {
			if err := unix.Fchownat(dirfd, name, uid, gid, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				return n, err
			}
			n++
		}
		if kind == unix.S_IFDIR {
			cfd, err := unix.Openat(dirfd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
			if err != nil {
				continue
			}
			m, err := giveUnder(cfd, dev, uid, gid, depth+1, budget)
			unix.Close(cfd)
			n += m
			if err != nil {
				return n, err
			}
		}
	}
	return n, nil
}

// Drop makes every thread of the process uid:gid with no supplementary group, no capability and no_new_privs. The bounding
// set is emptied when the process may (CAP_SETPCAP, which Docker's defaults include); with no_new_privs and no permitted
// capability, what is left in it can never be gained by an exec.
func Drop(uid, gid int) error {
	if hasCap(unix.CAP_SETPCAP) {
		for c := 0; c <= lastCap(); c++ {
			if _, _, e := syscall.AllThreadsSyscall(unix.SYS_PRCTL, unix.PR_CAPBSET_DROP, uintptr(c), 0); e != 0 && e != unix.EINVAL {
				return fmt.Errorf("the bounding set: %w", e)
			}
		}
	}
	if _, _, e := syscall.AllThreadsSyscall(unix.SYS_PRCTL, unix.PR_SET_NO_NEW_PRIVS, 1, 0); e != 0 {
		return fmt.Errorf("no_new_privs: %w", e)
	}
	// Ambient capabilities came with kernel 4.3; EINVAL means none can be there.
	if _, _, e := syscall.AllThreadsSyscall(unix.SYS_PRCTL, unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0); e != 0 && e != unix.EINVAL {
		return fmt.Errorf("the ambient set: %w", e)
	}
	// Go's own calls change every thread.
	if err := syscall.Setgroups([]int{}); err != nil {
		return fmt.Errorf("the groups: %w (the container needs the SETGID capability to start as root)", err)
	}
	if err := syscall.Setresgid(gid, gid, gid); err != nil {
		return fmt.Errorf("the group: %w (the container needs the SETGID capability to start as root)", err)
	}
	if err := syscall.Setresuid(uid, uid, uid); err != nil {
		return fmt.Errorf("the user: %w (the container needs the SETUID capability to start as root)", err)
	}
	// Leaving uid 0 cleared the permitted and effective sets (no keep-caps); the inheritable set is cleared here.
	hdr := &unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	data := &[2]unix.CapUserData{}
	if _, _, e := syscall.AllThreadsSyscall(unix.SYS_CAPSET, uintptr(unsafe.Pointer(hdr)), uintptr(unsafe.Pointer(&data[0])), 0); e != 0 {
		return fmt.Errorf("the inheritable set: %w", e)
	}
	return nil
}

// Verify reads every thread's status and fails unless each is uid:gid with no group, no capability and no_new_privs.
func Verify(uid, gid int) error {
	tasks, err := filepath.Glob("/proc/self/task/*/status")
	if err != nil || len(tasks) == 0 {
		return errors.New("the threads' status cannot be read")
	}
	for _, t := range tasks {
		st, err := readStatus(t)
		if err != nil {
			return err
		}
		u, g := strconv.Itoa(uid), strconv.Itoa(gid)
		for key, want := range map[string]string{
			"Uid": u + " " + u + " " + u + " " + u, "Gid": g + " " + g + " " + g + " " + g, "Groups": "",
			"CapInh": "0000000000000000", "CapPrm": "0000000000000000", "CapEff": "0000000000000000", "CapAmb": "0000000000000000",
			"NoNewPrivs": "1",
		} {
			if got, ok := st[key]; (ok || key != "CapAmb") && got != want {
				return fmt.Errorf("after dropping root, %s is %q, not %q", key, got, want)
			}
		}
	}
	return nil
}

// Status reads the fields of a /proc status file, their values with runs of white space made one space.
func readStatus(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if ok {
			out[k] = strings.Join(strings.Fields(v), " ")
		}
	}
	return out, sc.Err()
}

func hasCap(c int) bool {
	st, err := readStatus("/proc/self/status")
	if err != nil {
		return false
	}
	eff, err := strconv.ParseUint(st["CapEff"], 16, 64)
	return err == nil && eff&(1<<uint(c)) != 0
}

// lastCap is the kernel's highest capability number.
func lastCap() int {
	b, err := os.ReadFile("/proc/sys/kernel/cap_last_cap")
	if err != nil {
		return 63
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || n < 0 || n > 63 {
		return 63
	}
	return n
}
