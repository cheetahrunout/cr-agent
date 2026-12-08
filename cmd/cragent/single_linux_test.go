//go:build linux

package main

import "testing"

func TestSingleInstanceLinux(t *testing.T) {
	home := t.TempDir()
	release, running := singleInstance(home)
	if running {
		t.Fatal("the first agent was told another runs")
	}
	if _, again := singleInstance(home); !again {
		t.Fatal("a second agent on the same state folder was allowed")
	}
	release()
	release2, running := singleInstance(home)
	if running {
		t.Fatal("the lock outlived its agent")
	}
	release2()
}
