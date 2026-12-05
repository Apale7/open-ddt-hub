//go:build windows

package shell

import (
	"fmt"
	"strings"
)

func (m *Manager) appendProDiagnostics(b *strings.Builder, st AppState) string {
	return "-"
}

func (m *Manager) appendProOverviewDiag(b *strings.Builder, st AppState) {
	fmt.Fprintf(b, "概况: 账号库=%d组/%d号 | 会话=%d个(临时调序=%s)\n",
		len(st.Groups), len(st.Accounts), len(st.Sessions), boolCN(st.SessionOrderCustomized))
}
