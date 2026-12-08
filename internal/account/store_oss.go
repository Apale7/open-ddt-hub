package account

type ProPreferences struct{}

func defaultProPreferences() ProPreferences {
	return ProPreferences{}
}

func normalizeProPreferences(p Preferences) Preferences {
	return p
}

func cloneProPreferences(p Preferences) Preferences {
	return p
}

func (s *Store) pruneRemovedAccountsProLocked(_ ...string) {}

type ProStoreFields struct{}
