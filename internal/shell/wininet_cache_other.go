//go:build !windows

package shell

func purgeLoopbackWinINetAssetCache(keepPrefix string) int {
	return 0
}
