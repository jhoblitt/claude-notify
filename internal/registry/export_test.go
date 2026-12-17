package registry

import "os"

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
