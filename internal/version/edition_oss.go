package version

// PublicEdition returns the public API edition identifier for the open-source edition.
func PublicEdition() string {
	return "oss"
}

// PublicAppName returns the user-facing application name for the open-source edition.
func PublicAppName() string {
	return "Open DDT Hub"
}
