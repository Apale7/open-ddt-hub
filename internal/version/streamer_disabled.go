package version

// StreamerEdition is false in standard and open-source builds.
const StreamerEdition = false

// Channel returns empty string for the default release channel.
func Channel() string { return "" }
