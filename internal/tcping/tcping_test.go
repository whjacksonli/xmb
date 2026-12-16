package tcping

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
)

func TestProbeOnceAndBatch(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen loopback: %v", err)
	}
	defer ln.Close()

	var accepted atomic.Int32
	acceptEvents := make(chan struct{}, 16)
	go func() {
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			accepted.Add(1)
			select {
			case acceptEvents <- struct{}{}:
			default:
			}
			_ = conn.Close()
		}
	}()

	port := ln.Addr().(*net.TCPAddr).Port

	t.Run("reachable loopback returns median latency", func(t *testing.T) {
		ms, ok := ProbeOnce(context.Background(), "127.0.0.1", port, 3, time.Second)
		if !ok {
			t.Fatalf("expected ok=true, got false")
		}
		if ms < 1 {
			t.Fatalf("expected latency >= 1ms, got %d", ms)
		}
		deadline := time.After(500 * time.Millisecond)
		for accepted.Load() < 3 {
			select {
			case <-acceptEvents:
			case <-deadline:
				t.Fatalf("expected 3 TCP handshakes, got %d", accepted.Load())
			}
		}
	})

	t.Run("closed port reports failure", func(t *testing.T) {
		deadLn, dErr := net.Listen("tcp", "127.0.0.1:0")
		if dErr != nil {
			t.Fatalf("listen dead port: %v", dErr)
		}
		deadPort := deadLn.Addr().(*net.TCPAddr).Port
		_ = deadLn.Close()

		ms, ok := ProbeOnce(context.Background(), "127.0.0.1", deadPort, 3, 150*time.Millisecond)
		if ok || ms != 0 {
			t.Fatalf("expected failure (0, false), got (%d, %v)", ms, ok)
		}
	})

	t.Run("batch preserves target order", func(t *testing.T) {
		deadLn, dErr := net.Listen("tcp", "127.0.0.1:0")
		if dErr != nil {
			t.Fatalf("listen dead port: %v", dErr)
		}
		deadPort := deadLn.Addr().(*net.TCPAddr).Port
		_ = deadLn.Close()

		results := ProbeBatch(context.Background(), []agentproto.ProbeTarget{
			{ForwardID: 101, Host: "127.0.0.1", Port: port},
			{ForwardID: 102, Host: "127.0.0.1", Port: deadPort},
		}, 150*time.Millisecond)
		if len(results) != 2 {
			t.Fatalf("expected 2 results, got %d", len(results))
		}
		if results[0].ForwardID != 101 || !results[0].OK || results[0].LatencyMs < 1 {
			t.Fatalf("unexpected first result: %+v", results[0])
		}
		if results[1].ForwardID != 102 || results[1].OK {
			t.Fatalf("unexpected second result: %+v", results[1])
		}
	})
}
