package cli

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

// sample is a value an option takes, for the tests.
func sample(o Option) string {
	switch {
	case len(o.Values) > 0:
		return o.Values[0]
	case o.Arg != "":
		return "x1"
	}
	return ""
}

// cragent status and cragent --status are one command, for every option of the table, with or without its value, and
// with the agent's own flags before or after.
func TestBothSpellings(t *testing.T) {
	g := env(map[string]string{"CR_SERVER": "127.0.0.1:8080"}) // so --server-key-file alone is allowed
	for _, o := range Table {
		v := sample(o)
		word, flag := []string{o.Name}, []string{"--" + o.Name}
		if v != "" {
			word, flag = append(word, v), append(flag, v)
		}
		a, err1 := Parse(word, g)
		b, err2 := Parse(flag, g)
		c, err3 := Parse(append([]string{"--home", `C:\cr`, "--console"}, word...), g)
		if err1 != nil || err2 != nil || err3 != nil {
			t.Fatalf("%s: %v %v %v", o.Name, err1, err2, err3)
		}
		if !reflect.DeepEqual(a, b) {
			t.Errorf("%s: word %+v, flag %+v", o.Name, a, b)
		}
		if c.Cmd != a.Cmd || !reflect.DeepEqual(c.Set, a.Set) || len(c.Flags) != 3 {
			t.Errorf("%s after the agent's flags: %+v", o.Name, c)
		}
		switch o.Then {
		case Exits:
			if a.Cmd != o.Name || (v != "" && (len(a.Args) != 1 || a.Args[0] != v)) {
				t.Errorf("%s: %+v", o.Name, a)
			}
		default:
			want := v
			if want == "" {
				want = "on"
			}
			if a.Cmd != "" || a.Set[o.Name] != want {
				t.Errorf("%s: %+v", o.Name, a)
			}
		}
		if o.Short != "" {
			if s, err := Parse([]string{"-" + o.Short}, nil); err != nil || s.Cmd != o.Name {
				t.Errorf("-%s: %+v %v", o.Short, s, err)
			}
		}
		if eq, err := Parse([]string{"--" + o.Name + "=" + v}, g); v != "" && (err != nil || !reflect.DeepEqual(eq, b)) {
			t.Errorf("--%s=%s: %+v %v", o.Name, v, eq, err)
		}
	}
}

// A variable sets an option the same way; an option typed on the line wins over it.
func TestVariables(t *testing.T) {
	g := env(map[string]string{"CR_SERVER": "10.0.0.2:8080", "CR_LOG_LEVEL": "debug", "CR_PAIR_CODE": "AAAA-BBBB-CC"})
	inv, err := Parse(nil, g)
	if err != nil || inv.Cmd != "" {
		t.Fatal(inv, err)
	}
	if v, ok := inv.Value("own-server", g); !ok || v != "10.0.0.2:8080" {
		t.Fatalf("variable: %q %v", v, ok)
	}
	if inv.Typed("own-server") {
		t.Fatal("a variable counted as typed")
	}
	inv, _ = Parse([]string{"--own-server", "127.0.0.1:9000", "--log-level", "info"}, g)
	if v, _ := inv.Value("own-server", g); v != "127.0.0.1:9000" {
		t.Fatalf("typed lost to the variable: %q", v)
	}
	if v, _ := inv.Value("log-level", g); v != "info" {
		t.Fatalf("log level %q", v)
	}
	if v, ok := inv.Value("managed", g); ok || v != "" {
		t.Fatal("a switch without a variable has a value")
	}
	// Every variable the table names is one of the CR_ family.
	for _, o := range Table {
		if o.Env != "" && !strings.HasPrefix(o.Env, "CR_") {
			t.Errorf("%s: variable %s", o.Name, o.Env)
		}
	}
}

func TestRefusals(t *testing.T) {
	for _, args := range [][]string{
		{"--no-such-option"},
		{"nonsense"},
		{"h"},
		{"--pair"},
		{"--strata", "maybe"},
		{"strata", "maybe"},
		{"--autostart"},
		{"--status", "--models"},
		{"--status", "--pair", "x"},
		{"--own-server", "1.2.3.4:5", "--managed"},
		{"--server-key-file", "k.txt"},
		{"--managed=yes"},
		{"--pair", "a", "--pair", "b"},
		{"--home"},
		{"--pair", "a", "extra"},
	} {
		if _, err := Parse(args, nil); err == nil || !errors.Is(err, ErrUsage) {
			t.Errorf("%v: %v", args, err)
		}
	}
	// --server-key-file alone goes with CR_SERVER.
	if _, err := Parse([]string{"--server-key-file", "k.txt"}, env(map[string]string{"CR_SERVER": "1.2.3.4:5"})); err != nil {
		t.Fatal(err)
	}
}

// The container's older words, and the words a command takes of its own.
func TestCommandWords(t *testing.T) {
	for _, c := range []struct {
		args []string
		cmd  string
		rest []string
	}{
		{[]string{"hf-token", "--clear"}, "hf-token-clear", nil},
		{[]string{"--hf-token", "--clear"}, "hf-token-clear", nil},
		{[]string{"models", "scan"}, "models", []string{"scan"}},
		{[]string{"models", "add", "a.gguf", "b.gguf"}, "models", []string{"add", "a.gguf", "b.gguf"}},
		{[]string{"models", "add", "--all"}, "models", []string{"add", "--all"}},
		{[]string{"status", "--health"}, "status", []string{"--health"}},
		{[]string{"--logs", "--no-open"}, "logs", []string{"--no-open"}},
		{[]string{"approve"}, "approve", nil},
		{[]string{"--approve"}, "approve", nil},
		{[]string{"--deny", "model-a"}, "deny", []string{"model-a"}},
		{[]string{"status", "--home", "/state"}, "status", nil},
	} {
		inv, err := Parse(c.args, nil)
		if err != nil || inv.Cmd != c.cmd || len(inv.Args) != len(c.rest) || (len(c.rest) > 0 && !reflect.DeepEqual(inv.Args, c.rest)) {
			t.Errorf("%v: %+v %v", c.args, inv, err)
		}
	}
	// "run" starts the agent with the flags that follow (the image's own start).
	inv, err := Parse([]string{"run", "--no-tray", "--models-dir", "/models"}, nil)
	if err != nil || inv.Cmd != "" || inv.Set["models-dir"] != "/models" || !reflect.DeepEqual(inv.Flags, []string{"--no-tray"}) {
		t.Fatalf("run: %+v %v", inv, err)
	}
	if !inv.Run {
		t.Fatal("run not marked: in a container only cragent run starts the agent")
	}
	if inv, _ := Parse([]string{"pair", "K7M2-9QWD-X3"}, nil); inv.Run || inv.Set["pair"] == "" {
		t.Fatalf("pair: %+v", inv)
	}
}

// The help lists every option, grouped, with its variable, and examples; the container's says why some do nothing there.
func TestHelpListsEveryOption(t *testing.T) {
	for _, container := range []bool{false, true} {
		h := Help(container)
		for _, o := range Table {
			if !strings.Contains(h, "--"+o.Name) {
				t.Errorf("container=%v: --%s missing", container, o.Name)
			}
			if o.Env != "" && !strings.Contains(h, "["+o.Env+"]") && !(container && o.Container != "") {
				t.Errorf("container=%v: %s missing", container, o.Env)
			}
			if container && o.Container != "" && !strings.Contains(h, o.Container) {
				t.Errorf("container: why --%s does nothing is missing", o.Name)
			}
		}
		for _, g := range groups[1:] {
			if !strings.Contains(h, g) {
				t.Errorf("container=%v: group %q missing", container, g)
			}
		}
	}
	h := Help(false)
	for _, want := range []string{"Examples", "cragent --pair", "cragent --own-server 127.0.0.1:8080", "Ctrl+C", "s status", "10 minutes", "cragent --stop", "Exit codes"} {
		if !strings.Contains(h, want) {
			t.Errorf("help has no %q", want)
		}
	}
	// One line per option, each one short enough for a terminal.
	for _, l := range strings.Split(h, "\n") {
		if len([]rune(l)) > 160 {
			t.Errorf("a line of %d characters: %s", len([]rune(l)), l)
		}
	}
}
