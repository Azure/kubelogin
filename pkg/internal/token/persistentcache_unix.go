//go:build unix

package token

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
	"k8s.io/klog/v2"
)

// lockFileDir returns a private directory for the lock file, or an empty
// string if neither the user cache nor the UID-scoped temp directory is safe.
func lockFileDir() string {
	if cacheDir, err := os.UserCacheDir(); err == nil {
		if dir := prepareLockDir(filepath.Join(cacheDir, "kubelogin")); dir != "" {
			return dir
		}
	}
	return prepareLockDir(filepath.Join(os.TempDir(), fmt.Sprintf("kubelogin-%d", os.Geteuid())))
}

func prepareLockDir(path string) string {
	if !filepath.IsAbs(path) || os.MkdirAll(path, 0700) != nil {
		return ""
	}
	// System paths such as /var on macOS can be symlinks. Resolve only the
	// parent; a symlink at the lock directory itself must still be rejected.
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return ""
	}
	path = filepath.Join(parent, filepath.Base(path))
	fd, err := openSafeLockDir(path)
	if err != nil {
		return ""
	}
	unix.Close(fd)
	return path
}

// openSafeLockDir walks the absolute path through directory descriptors so
// symlinks and replaceable parents cannot redirect the lock to another file.
// The caller owns the returned descriptor.
func openSafeLockDir(path string) (int, error) {
	if !filepath.IsAbs(path) {
		return -1, unix.EINVAL
	}
	const flags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	fd, err := unix.Open("/", flags, 0)
	if err != nil {
		return -1, err
	}
	uid := int64(os.Geteuid())
	if cleaned := filepath.Clean(path); cleaned != "/" {
		for _, part := range strings.Split(strings.TrimPrefix(cleaned, "/"), "/") {
			var stat unix.Stat_t
			if err := unix.Fstat(fd, &stat); err != nil {
				unix.Close(fd)
				return -1, err
			}
			if stat.Mode&unix.S_IFMT != unix.S_IFDIR ||
				(stat.Mode&0022 != 0 && (stat.Mode&01000 == 0 || (stat.Uid != 0 && int64(stat.Uid) != uid))) {
				unix.Close(fd)
				return -1, unix.EACCES
			}
			next, err := unix.Openat(fd, part, flags, 0)
			unix.Close(fd)
			if err != nil {
				return -1, err
			}
			fd = next
		}
	}
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		unix.Close(fd)
		return -1, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR || int64(stat.Uid) != uid || stat.Mode&0022 != 0 {
		unix.Close(fd)
		return -1, unix.EACCES
	}
	return fd, nil
}

// acquireProcessLock attempts to acquire an exclusive file lock at the given path.
// It returns a function that releases the lock. If the lock cannot be acquired,
// it returns a no-op function so callers always get a valid unlock function.
func acquireProcessLock(path string) func() {
	noLock := func() {}
	if !filepath.IsAbs(path) {
		return noLock
	}
	dir, err := openSafeLockDir(filepath.Dir(path))
	if err != nil {
		klog.V(5).Infof("failed to open lock directory for %s: %v", path, err)
		return noLock
	}
	fd, err := unix.Openat(dir, filepath.Base(path),
		unix.O_CREAT|unix.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0600)
	unix.Close(dir)
	if err != nil {
		klog.V(5).Infof("failed to open lock file %s: %v", path, err)
		return noLock
	}
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		klog.V(5).Infof("failed to inspect lock file %s: %v", path, err)
		unix.Close(fd)
		return noLock
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || int64(stat.Uid) != int64(os.Geteuid()) || stat.Mode&0077 != 0 {
		klog.V(5).Infof("unsafe lock file %s", path)
		unix.Close(fd)
		return noLock
	}
	if err := unix.Flock(fd, unix.LOCK_EX); err != nil {
		klog.V(5).Infof("failed to acquire lock on %s: %v", path, err)
		unix.Close(fd)
		return noLock
	}
	return func() {
		if err := unix.Flock(fd, unix.LOCK_UN); err != nil {
			klog.V(5).Infof("failed to release lock on %s: %v", path, err)
		}
		unix.Close(fd)
	}
}
