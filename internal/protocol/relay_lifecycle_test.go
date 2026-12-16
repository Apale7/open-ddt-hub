package protocol

import (
	"bytes"
	"io"
	"net"
	"testing"
	"time"
)

func TestClassicRelayReconnectAndClose(t *testing.T) {
	b, err := StartClassicBridge(BridgeOptions{EnableTCPRelay: true})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	events, unsub := b.Subscribe()
	defer unsub()
	expect := func(kind string) {
		t.Helper()
		select {
		case ev := <-events:
			if ev.Type != kind {
				t.Fatalf("got %s, want %s", ev.Type, kind)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("missing %s", kind)
		}
	}
	game, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer game.Close()
	open := func(id uint64) (net.Conn, net.Conn, <-chan struct{}) {
		t.Helper()
		flash, local := net.Pipe()
		t.Cleanup(func() { flash.Close() })
		done := make(chan struct{})
		go func() {
			defer close(done)
			b.handleTCPConn(local, game.Addr().String(), "same channel", id)
		}()
		deadline := time.Now().Add(3 * time.Second)
		flash.SetDeadline(deadline)
		game.SetDeadline(deadline)
		if _, err := flash.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
		server, err := game.Accept()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { server.Close() })
		server.SetDeadline(deadline)
		if _, err := io.ReadFull(server, make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
		return flash, server, done
	}
	wait := func(done <-chan struct{}) {
		t.Helper()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("one-sided disconnect left the relay blocked")
		}
	}
	forward := func(from, to net.Conn, data []byte) {
		t.Helper()
		if _, err := from.Write(data); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, len(data))
		if _, err := io.ReadFull(to, buf); err != nil || !bytes.Equal(buf, data) {
			t.Fatalf("relay changed or lost data: %v", err)
		}
	}

	slow := b.tcpSerial.Add(1)
	old, oldServer, oldDone := open(b.tcpSerial.Add(1))
	expect(EventTCPConnected)
	flash, server, done := open(b.tcpSerial.Add(1))
	expect(EventTCPClosed)
	expect(EventTCPConnected)
	// Delayed application data and close from the old session must not
	// publish key, packet, or disconnect events into the new session.
	key := DefaultDDTKey
	first := encryptMockDDTPacket(buildPlainDDTPacket(0x50, 0, nil), &key)
	forward(oldServer, old, first)
	oldServer.Close()
	wait(oldDone)
	late, _, lateDone := open(slow)
	late.Close()
	wait(lateDone)
	if snap := b.Snapshot(); !snap.TCPConnected || snap.TCPKeyRecovered || snap.TCPPacketCount != 0 || len(events) != 0 {
		t.Fatal("old connection overwrote the current session")
	}
	forward(server, flash, first)
	expect(EventTCPKeyRecovered)
	expect(EventTCPPacket)
	flash.Close()
	wait(done)
	expect(EventTCPClosed)

	flash, server, done = open(b.tcpSerial.Add(1))
	expect(EventTCPConnected)
	// Even after the observer gives up, both directions stay transparent.
	forward(server, flash, make([]byte, maxDDTPacketSize+1))
	forward(flash, server, []byte("still connected"))
	b.ResetLoadCycle()
	expect(EventTCPClosed)
	server.Close()
	wait(done)
	if len(events) != 0 {
		t.Fatal("duplicate disconnect after reload")
	}
	_, _, done = open(b.tcpSerial.Add(1))
	expect(EventTCPConnected)
	b.Close()
	wait(done)
	expect(EventTCPClosed)
}

func TestClassicDecoderBoundsBeforeHandshake(t *testing.T) {
	d := NewClassicTCPDecoder("", nil, nil)
	key := DefaultDDTKey
	d.FeedCS(encryptMockDDTPacket(buildPlainDDTPacket(DDTCodeLogin, 0, nil), &key))
	d.FeedCS([]byte("pending"))
	invalid := make([]byte, maxDDTPacketSize)
	d.FeedSC(invalid)
	for range 10 {
		d.FeedSC(invalid)
		d.FeedCS(invalid)
	}
	if !d.scDesynced || !d.csDesynced || d.scBuf != nil || d.csBuf != nil {
		t.Fatal("unrecognized handshake retained data")
	}

	d = NewClassicTCPDecoder("", nil, nil)
	key = DefaultDDTKey
	d.FeedCS(encryptMockDDTPacket(buildPlainDDTPacket(DDTCodeLogin, 0, nil), &key))
	d.FeedCS(invalid)
	d.FeedCS([]byte{1})
	if !d.csDesynced || d.csBuf != nil {
		t.Fatal("unbounded pre-handshake client backlog")
	}
	// A valid maximum-length server packet must still work, including when
	// the last fragment contains bytes from the following packet.
	key = DefaultDDTKey
	maxPacket := encryptMockDDTPacket(buildPlainDDTPacket(0x50, 0, make([]byte, maxDDTPacketSize-DDTPacketHeaderSize)), &key)
	d.FeedSC(maxPacket[:len(maxPacket)-1])
	d.FeedSC([]byte{maxPacket[len(maxPacket)-1], 1})
	if !d.KeyRecovered() || d.scDesynced || len(d.scBuf) != 1 {
		t.Fatal("dropped valid fragmented server packet at the size limit")
	}
}
