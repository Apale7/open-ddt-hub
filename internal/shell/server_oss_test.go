//go:build windows

package shell

import (
	"testing"

	"ddt-hub/internal/account"
)

func verifyEditionPreferencesHooks(t *testing.T, srv *Server, prevPref account.Preferences) {}

func verifyEditionSessionHooks(t *testing.T, srv *Server, mgr *Manager) {}

func prepareEditionTestStore(store *account.Store) {}

func verifyEditionChannelIsolation(t *testing.T, mgr *Manager, label, reqID string) {}
