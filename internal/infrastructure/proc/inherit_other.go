//go:build !unix

package proc

// CloseInheritedOnExec is a no-op where a child inherits only the handles
// it is given explicitly (Windows): see the unix implementation (#486).
func CloseInheritedOnExec() error { return nil }
