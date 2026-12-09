//go:build windows

package main

// platformRun starts the control pipe (issue #7): cragent in a terminal reaches this agent, in the tray or in a window,
// through a pipe of this user only (internal/local). Nothing from the hub reaches it.
func (ap *app) platformRun() { ap.serveLocal() }
