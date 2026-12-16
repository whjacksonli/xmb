package tcping

import (
	"context"
	"math"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
)

const (
	DefaultAttempts    = 3
	DefaultDialTimeout = 3 * time.Second
	maxConcurrency     = 8
)

func ProbeOnce(ctx context.Context, host string, port int, attempts int, timeout time.Duration) (int, bool) {
	cleanHost := strings.TrimSpace(host)
	if strings.HasPrefix(cleanHost, "[") && strings.HasSuffix(cleanHost, "]") {
		cleanHost = cleanHost[1 : len(cleanHost)-1]
	}
	if cleanHost == "" || port < 1 || port > 65535 {
		return 0, false
	}
	if attempts <= 0 {
		attempts = DefaultAttempts
	}
	if timeout <= 0 {
		timeout = DefaultDialTimeout
	}

	addr := net.JoinHostPort(cleanHost, strconv.Itoa(port))
	samples := make([]int, 0, attempts)
	dialer := net.Dialer{Timeout: timeout}

	for range attempts {
		if ctx.Err() != nil {
			samples = append(samples, math.MaxInt)
			continue
		}
		start := time.Now()
		conn, err := dialer.DialContext(ctx, "tcp", addr)
		dur := time.Since(start)
		if err != nil {
			samples = append(samples, math.MaxInt)
			continue
		}
		_ = conn.Close()
		ms := int((dur + 500*time.Microsecond) / time.Millisecond)
		if ms < 1 {
			ms = 1
		}
		samples = append(samples, ms)
	}

	slices.Sort(samples)
	mid := samples[len(samples)/2]
	if mid == math.MaxInt {
		return 0, false
	}
	return mid, true
}

func ProbeBatch(ctx context.Context, targets []agentproto.ProbeTarget, timeout time.Duration) []agentproto.ProbeResultItem {
	if len(targets) == 0 {
		return nil
	}
	if timeout <= 0 {
		timeout = DefaultDialTimeout
	}

	out := make([]agentproto.ProbeResultItem, len(targets))
	sem := make(chan struct{}, maxConcurrency)
	var wg sync.WaitGroup

	for i, target := range targets {
		wg.Add(1)
		go func(idx int, t agentproto.ProbeTarget) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				out[idx] = agentproto.ProbeResultItem{ForwardID: t.ForwardID, OK: false}
				return
			}
			defer func() { <-sem }()

			ms, ok := ProbeOnce(ctx, t.Host, t.Port, DefaultAttempts, timeout)
			out[idx] = agentproto.ProbeResultItem{
				ForwardID: t.ForwardID,
				LatencyMs: ms,
				OK:        ok,
			}
		}(i, target)
	}
	wg.Wait()
	return out
}
