package registry

import (
	"os"
	"sync"
)

// The bounds of what events.yaml holds.
const (
	MaxRememberedText   = maxRememberedText
	MaxRememberedEvents = maxRememberedEvents
	MaxRememberedLabels = maxRememberedLabels
	MaxEventsBytes      = maxEventsBytes
)

// FailDirSync makes every directory sync fail with err until the returned
// function restores it.
func FailDirSync(err error) (restore func()) {
	saved := syncDir
	syncDir = func(*os.Root) error { return err }
	return func() { syncDir = saved }
}

// FailWrite makes every write of the file name fail with err, leaving the
// file as it was, until the returned function restores it.
func FailWrite(name string, err error) (restore func()) {
	saved := rename
	rename = func(root *os.Root, from, to string) error {
		if to == name {
			return err
		}
		return saved(root, from, to)
	}
	return func() { rename = saved }
}

// CountWrites counts the writes of the file name that reach it, until the
// returned function restores the seam.
func CountWrites(name string) (count func() int, restore func()) {
	saved := rename
	var mu sync.Mutex
	n := 0
	rename = func(root *os.Root, from, to string) error {
		err := saved(root, from, to)
		if err == nil && to == name {
			mu.Lock()
			n++
			mu.Unlock()
		}
		return err
	}
	return func() int {
			mu.Lock()
			defer mu.Unlock()
			return n
		}, func() {
			rename = saved
		}
}

// Crash releases s's directory as a process that died would: nothing is
// written, and s must not be used again.
func Crash(s *Store) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.lock.Close()
	s.lock = nil
	return err
}

// FailNextDirSync makes the next directory sync fail with err; later ones
// run as usual. The returned function restores it if none ran.
func FailNextDirSync(err error) (restore func()) {
	saved := syncDir
	syncDir = func(*os.Root) error {
		syncDir = saved
		return err
	}
	return func() { syncDir = saved }
}
