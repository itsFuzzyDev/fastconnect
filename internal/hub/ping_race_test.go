package hub

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// TestHubPairSurvivesPingBeforeBlockedWrite drives the real hub handlers and
// Hub.pair with a ping that arrives just before a relay write blocks. The hub
// read loop must receive the ping before any relay write to the device starts,
// then the relay write holds the device socket write lock past the library's
// 5 second control write timeout. Resuming the device reader must deliver every
// byte intact.
func TestHubPairSurvivesPingBeforeBlockedWrite(t *testing.T) {
	rig := newRelayRig(t)
	device, environment := rig.openSession(7450)
	device.SetReadLimit(maxDataMessageBytes)
	defer device.CloseNow()
	defer environment.CloseNow()
	dataClient, _ := rig.attachedDataSockets(t)

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	go environment.CloseRead(ctx)

	const chunkSize = 256 << 10
	const chunks = 64
	const total = int64(chunkSize * chunks)

	// The environment sends nothing until the ping has been read by the hub, so
	// dataClient.writing is false when the ping arrives.
	startWrites := make(chan struct{})
	envWriteDone := make(chan error, 1)
	go func() {
		<-startWrites
		for offset := int64(0); offset < total; offset += chunkSize {
			buf := make([]byte, chunkSize)
			fillPauseRelay(buf, offset)
			if err := environment.Write(ctx, websocket.MessageBinary, buf); err != nil {
				envWriteDone <- err
				return
			}
		}
		envWriteDone <- nil
	}()

	hookErr := make(chan error, 1)
	var hookOnce sync.Once
	hook := func() {
		hookOnce.Do(func() {
			close(startWrites)
			// The relay write to the paused device must be inside conn.Write and
			// stay there before this ping's callback returns.
			deadline := time.Now().Add(3 * time.Second)
			var since time.Time
			for {
				if dataClient.writing.Load() {
					if since.IsZero() {
						since = time.Now()
					} else if time.Since(since) >= 50*time.Millisecond {
						hookErr <- nil
						return
					}
				} else {
					since = time.Time{}
				}
				if time.Now().After(deadline) {
					hookErr <- errors.New("hub relay write never stayed blocked after a ping")
					return
				}
				time.Sleep(time.Millisecond)
			}
		})
	}
	dataClient.pingHook.Store(&hook)

	// The hub does not pong during the stall, so the peer ping call itself times
	// out after 300 ms. That ping call timeout is expected and does not touch the
	// socket.
	pingCtx, pingCancel := context.WithTimeout(ctx, 300*time.Millisecond)
	_ = device.Ping(pingCtx)
	pingCancel()

	if err := <-hookErr; err != nil {
		t.Fatal(err)
	}
	if got := dataClient.pings.Load(); got == 0 {
		t.Fatal("hub never read the ping")
	}

	// One long wait: stay past the library's 5 second control write timeout while
	// the device is still not reading.
	time.Sleep(6500 * time.Millisecond)

	rig.h.mu.Lock()
	liveCount := len(rig.h.liveSessions)
	rig.h.mu.Unlock()
	if liveCount != 1 {
		t.Fatalf("hub closed a healthy session during a blocked write after a ping: live sessions = %d, want 1", liveCount)
	}

	// Resume the device reader and check every byte.
	for received := int64(0); received < total; {
		typ, data, err := device.Read(ctx)
		if err != nil {
			t.Fatalf("device read after %d of %d bytes: %v", received, total, err)
		}
		if typ != websocket.MessageBinary {
			t.Fatalf("device received message type %v, want binary", typ)
		}
		if received+int64(len(data)) > total {
			t.Fatalf("device received %d bytes past the %d byte transfer", received+int64(len(data))-total, total)
		}
		for i, b := range data {
			if want := pauseRelayByte(received + int64(i)); b != want {
				t.Fatalf("byte %d = %d, want %d", received+int64(i), b, want)
			}
		}
		received += int64(len(data))
	}
	if err := <-envWriteDone; err != nil {
		t.Fatalf("environment write after resume: %v", err)
	}
	device.CloseNow()
	environment.CloseNow()
	rig.waitIdle()
}
