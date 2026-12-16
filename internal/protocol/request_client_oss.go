package protocol

import "net/url"

type bridgeProSnapshot struct{}

type bridgeProFields struct{}

func (b *ClassicBridge) isRawStreamTapActive() bool { return false }

func (b *ClassicBridge) fillProSnapshotLocked(_ *BridgeSnapshot) {}

func (b *ClassicBridge) syncProActiveClientLocked(_ string) {}

func (b *ClassicBridge) noteProProfileIDLocked(_ string) {}

func (b *ClassicBridge) captureSessionFromRequest(_ url.Values, _ []byte, _ string) {}
