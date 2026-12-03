//go:build desktop

package conf

import "context"

// Runtime-only callbacks installed by the native host. Never persisted.
type editionOptions struct {
	DesktopCheckUpdate   func(context.Context) (string, string, error)
	DesktopPrepareUpdate func(context.Context, string, func(int64, int64)) (func(), error)
}
