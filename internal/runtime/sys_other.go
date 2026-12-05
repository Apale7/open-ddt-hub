//go:build !windows

package runtime

func readOCXVersion(path string) string {
	return parseVersionFromFilename(path)
}

func discoverSystemOCXCandidates() []OCXCandidate {
	return nil
}
