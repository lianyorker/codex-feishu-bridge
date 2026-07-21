//go:build !windows

package winservice

import "context"

type RunFunc func(context.Context) error

func Run(_ string, _ RunFunc) (bool, error) { return false, nil }
