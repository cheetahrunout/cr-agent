//go:build !windows && !linux

package main

// platformRun starts nothing outside Linux and Windows.
func (ap *app) platformRun() {}
