//go:build linux

package confine

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// NoReparse refuses a path whose existing components, from root down, include a symbolic link: a planted link must never
// carry a write outside the folder. (Linux has no junctions; a bind mount inside the folder is the host's own doing.)
func NoReparse(root, path string) error {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errors.New("path leaves the folder")
	}
	cur := root
	for _, p := range append([]string{""}, strings.Split(rel, string(filepath.Separator))...) {
		cur = filepath.Join(cur, p)
		st, err := os.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return errors.New("the folder contains a link; refusing to write through it")
		}
	}
	return nil
}

// UnderRoot re-checks an open file: the path the kernel holds for it (/proc/self/fd/N, not the name it was opened by, which
// a link swapped in since could have redirected) must lie under the resolved root.
func UnderRoot(f *os.File, root string) error {
	got, err := os.Readlink("/proc/self/fd/" + strconv.Itoa(int(f.Fd())))
	if err != nil {
		return err
	}
	if strings.HasSuffix(got, " (deleted)") {
		return errors.New("the file was removed while open")
	}
	want, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(got, strings.TrimRight(want, "/")+"/") {
		return errors.New("the file resolved outside the folder")
	}
	return nil
}

// Links is how many names an open file has. A file with more than one is also reachable, and changeable, from elsewhere.
func Links(f *os.File) (uint32, error) {
	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	if s, ok := st.Sys().(*syscall.Stat_t); ok {
		return uint32(s.Nlink), nil
	}
	return 1, nil
}
