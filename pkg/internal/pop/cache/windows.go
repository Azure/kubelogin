//go:build windows

package cache

import (
	"github.com/AzureAD/microsoft-authentication-extensions-for-go/cache/accessor"
)

// newStorage creates a platform-specific accessor for Windows
func newStorage(cachePath string) (accessor.Accessor, error) {
	return accessor.New(cachePath)
}
