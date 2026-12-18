//go:build !unix

package main

import "os"

func subscribeReload() (<-chan os.Signal, func()) {
	return nil, func() {}
}
