//go:build linux

package power

import (
	"time"

	"golang.org/x/sys/unix"
)

// Linux gives a program in a container no notice before the machine sleeps. Watch therefore looks every few seconds at how
// far two clocks moved against CLOCK_MONOTONIC, which stands still while the machine sleeps: CLOCK_BOOTTIME, which counts
// the time asleep, and the wall clock, which a VM (Docker Desktop's, after the Windows PC woke) sets forward. A jump of more
// than the threshold means the machine slept or its VM was paused. The handler then gets Suspend and Resume at once: the
// agent drops its stale link, reconnects and checks a kept engine before it is used again (ruling B12, as far as Linux lets).

const (
	watchEvery     = 2 * time.Second
	jumpThreshold  = 10 * time.Second
	maxPlausibleDT = 1000 * 24 * time.Hour
)

// reading is one look at the three clocks.
type reading struct {
	mono, boot time.Duration
	wall       time.Time
}

func readClocks() reading {
	var m, b unix.Timespec
	_ = unix.ClockGettime(unix.CLOCK_MONOTONIC, &m)
	_ = unix.ClockGettime(unix.CLOCK_BOOTTIME, &b)
	return reading{mono: time.Duration(m.Nano()), boot: time.Duration(b.Nano()), wall: time.Now().Round(0)}
}

// jumped reports whether, between two readings, the clocks that count sleep moved more than threshold beyond the one that
// does not.
func jumped(prev, cur reading, threshold time.Duration) bool {
	dm := cur.mono - prev.mono
	db := cur.boot - prev.boot
	dw := cur.wall.Sub(prev.wall)
	if dw > maxPlausibleDT { // the wall clock was set by hand far ahead: not a sleep worth acting on twice
		dw = 0
	}
	return db-dm > threshold || dw-dm > threshold
}

// Watch calls fn with Suspend then Resume after each jump it sees. stop ends the watch.
func Watch(fn func(Event)) (stop func(), err error) {
	return watch(fn, readClocks, watchEvery, jumpThreshold), nil
}

func watch(fn func(Event), read func() reading, every, threshold time.Duration) func() {
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		prev := read()
		for {
			select {
			case <-done:
				return
			case <-t.C:
			}
			cur := read()
			if jumped(prev, cur, threshold) {
				fn(Suspend)
				fn(Resume)
			}
			prev = cur
		}
	}()
	var once bool
	return func() {
		if !once {
			once = true
			close(done)
		}
	}
}
