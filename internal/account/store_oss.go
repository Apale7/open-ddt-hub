package account

type ProPreferences struct{}

func defaultProPreferences() ProPreferences {
	return ProPreferences{}
}

func normalizeProPreferences(p Preferences) Preferences {
	return p
}

type ProStoreFields struct{}
