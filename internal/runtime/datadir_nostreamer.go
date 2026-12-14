//go:build !streamer

package runtime

func extraStreamerManagedEntryKind(low string) managedEntryKind {
	return managedNone
}
