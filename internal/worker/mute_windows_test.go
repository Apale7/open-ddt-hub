//go:build windows

package worker

import (
	"slices"
	"testing"
	"testing/synctest"
)

func TestMuteUpdatesCoalesceWhileDriverBusy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := make(muteUpdates, 1)
		var applied []bool
		release := make(chan struct{})
		go q.run(false, func(muted bool) (int, error) {
			applied = append(applied, muted)
			<-release
			return 1, nil
		})
		q.replace(true)
		synctest.Wait()
		for range 100 {
			q.replace(false)
			q.replace(true)
		}
		q.replace(false)
		synctest.Wait()
		if !slices.Equal(applied, []bool{true}) {
			t.Fatalf("concurrent driver calls: %v", applied)
		}
		close(release)
		synctest.Wait()
		q.replace(false)
		close(q)
		synctest.Wait()
		if !slices.Equal(applied, []bool{true, false}) {
			t.Fatalf("expected one final unmute, got %v", applied)
		}
	})
}
