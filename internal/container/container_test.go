package container

import "testing"

func TestRuntime(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == "CR_RUNTIME" {
				return v
			}
			return ""
		}
	}
	none := func(string) bool { return false }
	docker := func(p string) bool { return p == "/.dockerenv" }
	podman := func(p string) bool { return p == "/run/.containerenv" }
	for _, c := range []struct {
		name   string
		getenv func(string) string
		goos   string
		exists func(string) bool
		want   string
	}{
		{"plain Windows", env(""), "windows", none, "native"},
		{"plain Linux", env(""), "linux", none, "native"},
		{"Docker", env(""), "linux", docker, "container"},
		{"Podman", env(""), "linux", podman, "container"},
		{"said so", env("container"), "linux", none, "container"},
		{"said so, any case", env(" Container "), "windows", none, "container"},
		{"a marker file on Windows is a file, not a container", env(""), "windows", docker, "native"},
		{"anything else is not a container", env("yes"), "linux", none, "native"},
	} {
		if got := runtimeOf(c.getenv, c.goos, c.exists); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}
