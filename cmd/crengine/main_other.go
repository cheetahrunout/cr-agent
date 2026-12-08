//go:build !linux

// Command crengine is the runner of the container's engine service; it exists on Linux only.
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "crengine runs only in the Linux engine container")
	os.Exit(2)
}
