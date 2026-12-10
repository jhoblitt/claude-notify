package registry

import "os"

// FailDirSync makes every directory sync fail with err until the returned
// function restores it.
func FailDirSync(err error) (restore func()) {
	saved := syncDir
	syncDir = func(*os.Root) error { return err }
	return func() { syncDir = saved }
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
