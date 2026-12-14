package runtime

func extraProManagedEntryKind(low string) managedEntryKind {
	return managedNone
}

func extraProShouldSkipCopyRel(topLow, relSlashLow string) bool {
	return false
}
