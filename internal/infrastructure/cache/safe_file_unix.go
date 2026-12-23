//go:build unix

package cache

import "syscall"

// noFollowNonBlock makes open refuse a symbolic link and not wait on a pipe.
const noFollowNonBlock = syscall.O_NOFOLLOW | syscall.O_NONBLOCK
