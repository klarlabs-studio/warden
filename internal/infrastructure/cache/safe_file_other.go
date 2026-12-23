//go:build !unix

package cache

// noFollowNonBlock is empty where open has no such flags; openRegular's
// Lstat and SameFile checks still refuse a link or a swapped file.
const noFollowNonBlock = 0
