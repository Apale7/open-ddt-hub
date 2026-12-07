package account

type StreamerPreferences struct{}

func defaultStreamerPreferences() StreamerPreferences { return StreamerPreferences{} }

func normalizeStreamerPreferences(p Preferences) Preferences { return p }

func cloneStreamerPreferences(p Preferences) Preferences { return p }
