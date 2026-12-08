//go:build linux

package power

import (
	"sync"
	"testing"
	"time"
)

func TestJumped(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	base := reading{mono: time.Hour, boot: time.Hour, wall: t0}
	cases := []struct {
		name string
		cur  reading
		want bool
	}{
		{"a normal tick", reading{mono: time.Hour + 2*time.Second, boot: time.Hour + 2*time.Second, wall: t0.Add(2 * time.Second)}, false},
		{"a little NTP slew", reading{mono: time.Hour + 2*time.Second, boot: time.Hour + 2*time.Second, wall: t0.Add(5 * time.Second)}, false},
		{"slept, boot clock says so", reading{mono: time.Hour + 2*time.Second, boot: time.Hour + 30*time.Minute, wall: t0.Add(30 * time.Minute)}, true},
		{"VM paused, only the wall clock says so", reading{mono: time.Hour + 2*time.Second, boot: time.Hour + 2*time.Second, wall: t0.Add(10 * time.Minute)}, true},
		{"wall clock set back", reading{mono: time.Hour + 2*time.Second, boot: time.Hour + 2*time.Second, wall: t0.Add(-time.Hour)}, false},
	}
	for _, c := range cases {
		if got := jumped(base, c.cur, 10*time.Second); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestWatchCallsSuspendThenResume(t *testing.T) {
	var mu sync.Mutex
	r := reading{mono: time.Hour, boot: time.Hour, wall: time.Unix(1_800_000_000, 0)}
	read := func() reading {
		mu.Lock()
		defer mu.Unlock()
		return r
	}
	events := make(chan Event, 4)
	stop := watch(func(e Event) { events <- e }, read, 10*time.Millisecond, 10*time.Second)
	defer stop()
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	r.wall = r.wall.Add(time.Hour) // the machine slept
	mu.Unlock()
	if e := <-events; e != Suspend {
		t.Fatalf("first %v", e)
	}
	if e := <-events; e != Resume {
		t.Fatalf("second %v", e)
	}
	select {
	case e := <-events:
		t.Fatalf("one jump gave a third event %v", e)
	case <-time.After(100 * time.Millisecond):
	}
}
