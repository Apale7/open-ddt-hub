//go:build windows

package worker

import (
	"strings"

	"ddt-hub/internal/loading"
	"ddt-hub/internal/protocol"
)

// Keep the auxiliary observers in all modes. Do not rely on the shell
// withholding its cache URL: the worker enforces its launch policy as well.
func workerBridgeOptions(p loading.Policy, cacheURL, token string) protocol.BridgeOptions {
	opts := protocol.BridgeOptions{
		EnableTCPRelay:           true,
		BindPolicyPort843:        true,
		EnableStreamerCatalogTap: needsStreamerCatalogTap(),
	}
	if !p.LoginXML || strings.TrimSpace(cacheURL) == "" {
		return opts
	}
	opts.SharedAssetCacheURL = cacheURL
	opts.SharedAssetCacheToken = token
	opts.LoginXMLOnly = !p.GameAssets
	opts.EnableFlashSiteCache = p.GameAssets
	opts.EnableMovieProxy = p.GameAssets
	opts.EnableSOLDisable = p.GameAssets
	opts.UsePerHostMoviePath = p.GameAssets
	opts.EnableTurboAMF3 = p.GameAssets && p.TurboAMF3
	return opts
}
