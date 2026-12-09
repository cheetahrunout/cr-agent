//go:build !linux

package container

// DropRoot does nothing outside Linux: there is no container image there.
func DropRoot() ([]string, error) { return nil, nil }
