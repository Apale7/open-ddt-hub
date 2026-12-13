Windows binding from github.com/jchv/go-webview2, revision 56598839c808 (MIT, see LICENSE).
Only pkg/edge (Go 1.18+) and internal/w32 are kept here. The loader still comes from go.mod.
The local copy lets chromium.go return synchronous and callback errors to the host,
guard missing COM results and stop the nested message pump on failure or shutdown.
The upstream unexported callback handlers cannot be replaced by a wrapper around Embed.
When updating, retain these changes and run the controller failure and recovery tests.
