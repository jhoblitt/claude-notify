package registry

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// InUse reports whether a store holds dir, by trying for a shared lock on
// its lock file and letting it go at once. It creates nothing: a directory
// or lock file that does not exist is not in use. A store opened in the
// instant the shared lock is held waits it out (lockPatiently).
func InUse(dir string) (bool, error) {
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("opening registry directory: %w", err)
	}
	f, err := root.Open(lockFile)
	err = errors.Join(err, root.Close())
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		if f != nil {
			err = errors.Join(err, f.Close())
		}
		return false, fmt.Errorf("opening registry lock in %s: %w", dir, err)
	}
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
	closeErr := f.Close()
	switch {
	case errors.Is(err, syscall.EWOULDBLOCK):
		return true, nil
	case err != nil:
		return false, errors.Join(fmt.Errorf("testing registry lock in %s: %w", dir, err), closeErr)
	}
	return false, closeErr
}
