package hub

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/coder/websocket"
)

const pauseRelayChunk = 16 << 10

func pauseRelayByte(offset int64) byte {
	return byte(offset*31 + 7)
}

func fillPauseRelay(buf []byte, offset int64) {
	for i := range buf {
		buf[i] = pauseRelayByte(offset + int64(i))
	}
}

// attachedDataSockets returns the hub-side data sockets for the one live session.
func (r *relayRig) attachedDataSockets(t *testing.T) (client, environment *dataSocket) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		r.h.mu.Lock()
		var s *liveSession
		for live := range r.h.liveSessions {
			s = live
			break
		}
		r.h.mu.Unlock()
		if s != nil {
			s.mu.Lock()
			client, environment = s.client, s.environmentConn
			s.mu.Unlock()
			if client != nil && environment != nil {
				return client, environment
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("hub did not attach both data sockets")
		}
		time.Sleep(time.Millisecond)
	}
}

// TestHubPairSurvivesStalledClientWithPingsFromBothSides drives the real
// Hub.pair through the real hubs handlers. The device stops reading after the
// first messages while the environment keeps sending. Both peers send pings.
// Small transfers fit socket buffers and never block the hub writer. The large
// transfer holds the hub's write lock past coder/websocket's 5 second control
// timeout, which used to make the hub drop the healthy session.
func TestHubPairSurvivesStalledClientWithPingsFromBothSides(t *testing.T) {
	cases := []struct {
		name      string
		total     int64
		mustBlock bool
	}{
		{"small fits socket buffers", 4 << 10, false},
		{"one mibibyte may fit socket buffers", 1 << 20, false},
		{"large transfer holds hub write lock", 32 << 20, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runStalledRelay(t, tc.total, tc.mustBlock)
		})
	}
}

func runStalledRelay(t *testing.T, total int64, mustBlock bool) {
	t.Helper()
	rig := newRelayRig(t)
	device, environment := rig.openSession(7400)
	dataClient, _ := rig.attachedDataSockets(t)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	defer device.CloseNow()
	defer environment.CloseNow()
	// The environment reads control frames from the hub. The device
	// deliberately does not read until the stall ends.
	go environment.CloseRead(ctx)

	chunks := int((total + pauseRelayChunk - 1) / pauseRelayChunk)
	next := make(chan struct{})
	ack := make(chan error, 1)
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		for offset := int64(0); offset < total; {
			select {
			case <-next:
			case <-ctx.Done():
				ack <- ctx.Err()
				return
			}
			n := int64(pauseRelayChunk)
			if rem := total - offset; n > rem {
				n = rem
			}
			buf := make([]byte, n)
			fillPauseRelay(buf, offset)
			err := environment.Write(ctx, websocket.MessageBinary, buf)
			ack <- err
			if err != nil {
				return
			}
			offset += n
		}
	}()

	// A healthy hub toggles writing around each short write. A write blocked on
	// the stalled device stays true across every sample.
	blocked := make(chan struct{})
	stopMonitor := make(chan struct{})
	defer close(stopMonitor)
	go func() {
		ticker := time.NewTicker(2 * time.Millisecond)
		defer ticker.Stop()
		var since time.Time
		for {
			select {
			case <-stopMonitor:
				return
			case <-ticker.C:
				if dataClient.writing.Load() {
					if since.IsZero() {
						since = time.Now()
					} else if time.Since(since) >= 30*time.Millisecond {
						close(blocked)
						return
					}
				} else {
					since = time.Time{}
				}
			}
		}
	}()

	sentChunks := 0
	parked := false
	for sentChunks < chunks {
		select {
		case <-blocked:
			parked = true
		default:
		}
		if parked {
			break
		}
		next <- struct{}{}
		if err := <-ack; err != nil {
			t.Fatalf("environment write after %d chunks: %v", sentChunks, err)
		}
		sentChunks++
		// Leave the environment peer parked between writes so a ping never
		// waits on its own blocked data write.
		time.Sleep(3 * time.Millisecond)
	}
	if !parked {
		// All bytes are queued. Wait until the hub either blocks on the stalled
		// device or finishes draining and stays idle.
		idleSince := time.Now()
		deadline := time.Now().Add(2 * time.Second)
		for !parked {
			select {
			case <-blocked:
				parked = true
				continue
			default:
			}
			if dataClient.writing.Load() {
				idleSince = time.Now()
			} else if time.Since(idleSince) >= 50*time.Millisecond {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("hub writer neither blocked nor became idle")
			}
			time.Sleep(2 * time.Millisecond)
		}
	}
	if mustBlock && !parked {
		t.Fatalf("hub write never blocked after feeding all %d chunks", chunks)
	}

	// Ping from the device while the hub holds the device write lock. The hub
	// never sends pongs on data sockets, so a ping timeout here is normal.
	if parked {
		const pause = 6500 * time.Millisecond
		pingCtx, pingCancel := context.WithTimeout(ctx, 300*time.Millisecond)
		started := time.Now()
		_ = device.Ping(pingCtx)
		pingCancel()
		// Ping from the environment while its hub reader is blocked too.
		envPingCtx, envPingCancel := context.WithTimeout(ctx, 300*time.Millisecond)
		_ = environment.Ping(envPingCtx)
		envPingCancel()
		deadline := time.Now().Add(time.Second)
		for dataClient.pings.Load() == 0 {
			if time.Now().After(deadline) {
				t.Fatal("hub did not receive the device ping during the stall")
			}
			time.Sleep(time.Millisecond)
		}
		if remain := pause - time.Since(started); remain > 0 {
			time.Sleep(remain)
		}
	} else {
		envPingCtx, envPingCancel := context.WithTimeout(ctx, 300*time.Millisecond)
		err := environment.Ping(envPingCtx)
		envPingCancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("environment ping without hub data pongs = %v, want deadline exceeded", err)
		}
		pingCtx, pingCancel := context.WithTimeout(ctx, 300*time.Millisecond)
		_ = device.Ping(pingCtx)
		pingCancel()
		deadline := time.Now().Add(time.Second)
		for dataClient.pings.Load() == 0 {
			if time.Now().After(deadline) {
				t.Fatal("hub did not receive the device ping while the device reader was paused")
			}
			time.Sleep(time.Millisecond)
		}
		time.Sleep(300 * time.Millisecond)
	}

	// Resume both sides. The device must receive every byte intact.
	resume := make(chan error, 1)
	go func() {
		for sentChunks < chunks {
			next <- struct{}{}
			if err := <-ack; err != nil {
				resume <- err
				return
			}
			sentChunks++
		}
		resume <- nil
	}()
	received := int64(0)
	for received < total {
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
	if err := <-resume; err != nil {
		t.Fatalf("environment resumed write: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for dataClient.pings.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("hub never received the device ping")
		}
		time.Sleep(time.Millisecond)
	}
	if parked {
		// The environment ping was sent while the hub was blocked. The hub
		// still reads it without writing a pong.
		_, dataServer := rig.attachedDataSockets(t)
		for dataServer.pings.Load() == 0 {
			if time.Now().After(deadline) {
				t.Fatal("hub never read the environment ping sent during the stall")
			}
			time.Sleep(time.Millisecond)
		}
	}
	device.CloseNow()
	environment.CloseNow()
	<-writerDone
	rig.waitIdle()
}
