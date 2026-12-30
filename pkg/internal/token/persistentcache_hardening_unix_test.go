//go:build unix

package token

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity/cache"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

func isolatedLockDirs(t *testing.T) (string, string) {
	t.Helper()

	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "cache"))
	t.Setenv("TMPDIR", filepath.Join(root, "tmp"))
	require.NoError(t, os.MkdirAll(os.TempDir(), 0700))

	cacheRoot, err := os.UserCacheDir()
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(cacheRoot, 0700))
	cacheRoot, err = filepath.EvalSymlinks(cacheRoot)
	require.NoError(t, err)
	tempRoot, err := filepath.EvalSymlinks(os.TempDir())
	require.NoError(t, err)
	return filepath.Join(cacheRoot, "kubelogin"),
		filepath.Join(tempRoot, fmt.Sprintf("kubelogin-%d", os.Geteuid()))
}

func TestAcquireProcessLock_RejectsSymlink(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	target := filepath.Join(dir, "target")
	path := filepath.Join(dir, "cache-test.lock")
	require.NoError(t, os.Symlink(target, path))

	unlock := acquireProcessLock(path)
	require.NotNil(t, unlock)
	unlock()

	_, err = os.Lstat(target)
	require.ErrorIs(t, err, os.ErrNotExist, "the lock must not create the symlink target")
	info, err := os.Lstat(path)
	require.NoError(t, err)
	assert.True(t, info.Mode()&os.ModeSymlink != 0)
}

func TestAcquireProcessLock_CreatesPrivateFile(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	path := filepath.Join(dir, "cache-test.lock")
	unlock := acquireProcessLock(path)
	require.NotNil(t, unlock)
	defer unlock()

	info, err := os.Lstat(path)
	require.NoError(t, err)
	assert.True(t, info.Mode().IsRegular())
	assert.Equal(t, os.FileMode(0600), info.Mode().Perm())
}

func TestAcquireProcessLock_HoldsLock(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	path := filepath.Join(dir, "cache-test.lock")
	unlock := acquireProcessLock(path)
	defer unlock()

	other, err := os.OpenFile(path, os.O_RDWR, 0)
	require.NoError(t, err)
	defer other.Close()
	require.ErrorIs(t, unix.Flock(int(other.Fd()), unix.LOCK_EX|unix.LOCK_NB), unix.EWOULDBLOCK)
}

func TestAcquireProcessLock_RejectsReadableExistingFile(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, os.Chmod(dir, 0755))
	path := filepath.Join(dir, "cache-test.lock")
	require.NoError(t, os.WriteFile(path, nil, 0600))
	require.NoError(t, os.Chmod(path, 0644))

	unlock := acquireProcessLock(path)
	defer unlock()

	other, err := os.OpenFile(path, os.O_RDWR, 0)
	require.NoError(t, err)
	defer other.Close()
	require.NoError(t, unix.Flock(int(other.Fd()), unix.LOCK_EX|unix.LOCK_NB),
		"a readable existing lock file must be rejected before acquiring its lock")
	require.NoError(t, unix.Flock(int(other.Fd()), unix.LOCK_UN))
}

func TestLockFileDir_RejectsUnsafeCacheDirectory(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode os.FileMode
	}{
		{name: "group writable", mode: 0770},
		{name: "world writable", mode: 0707},
		{name: "symlink"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chosen, fallback := isolatedLockDirs(t)
			if tc.name == "symlink" {
				target := filepath.Join(t.TempDir(), "target")
				require.NoError(t, os.Mkdir(target, 0700))
				require.NoError(t, os.Symlink(target, chosen))
			} else {
				require.NoError(t, os.Mkdir(chosen, 0700))
				require.NoError(t, os.Chmod(chosen, tc.mode))
			}

			got := lockFileDir()
			assert.NotEqual(t, chosen, got)
			assert.True(t, got == "" || got == fallback, "unsafe cache directory must not lead to a shared lock directory: %q", got)
		})
	}
}

func TestLockFileDir_UnsafeFallbackReturnsEmpty(t *testing.T) {
	for _, kind := range []string{"regular file", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			chosen, fallback := isolatedLockDirs(t)
			require.NoError(t, os.WriteFile(chosen, nil, 0600))
			if kind == "symlink" {
				target := filepath.Join(t.TempDir(), "target")
				require.NoError(t, os.Mkdir(target, 0700))
				require.NoError(t, os.Symlink(target, fallback))
			} else {
				require.NoError(t, os.WriteFile(fallback, nil, 0600))
			}

			assert.Empty(t, lockFileDir())
		})
	}
}

func TestNewPersistentCache_NoSafeLockDirectory(t *testing.T) {
	chosen, fallback := isolatedLockDirs(t)
	require.NoError(t, os.WriteFile(chosen, nil, 0600))
	require.NoError(t, os.WriteFile(fallback, nil, 0600))

	workDir := t.TempDir()
	t.Chdir(workDir)
	original := cacheNewFunc
	t.Cleanup(func() { cacheNewFunc = original })

	called := false
	cacheNewFunc = func(opts *cache.Options) (azidentity.Cache, error) {
		called = true
		assert.Nil(t, opts)
		return azidentity.Cache{}, nil
	}

	assert.Empty(t, lockFileDir())
	_, err := newPersistentCache()
	require.NoError(t, err)
	assert.True(t, called, "cache creation must proceed without a safe lock directory")
	_, err = os.Lstat(filepath.Join(workDir, "cache-test.lock"))
	assert.ErrorIs(t, err, os.ErrNotExist, "the lock must not be created relative to the working directory")
}
