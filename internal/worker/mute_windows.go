//go:build windows

package worker

import "log"

// syncState is the only sender. Keep just the latest switch while WASAPI
// is busy, with one consumer so a slow old call cannot overwrite a new one.
type muteUpdates chan bool

func (q muteUpdates) replace(muted bool) {
	select {
	case <-q:
	default:
	}
	q <- muted
}

func (q muteUpdates) run(current bool, apply func(bool) (int, error)) {
	for muted := range q {
		if muted == current {
			continue
		}
		if _, err := apply(muted); err != nil {
			log.Printf("[worker] set mute failed: %v", err)
			continue
		}
		current = muted
	}
}
