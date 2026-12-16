package service

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"syscall"

	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/util/json_util"
	"github.com/whjacksonli/xmb/v2/internal/xray"
)

type bindConflict struct {
	tagA    string
	tagB    string
	listen  string
	listenB string
	port    int
	shared  transportBits
	refusal string
}

func (c bindConflict) String() string {
	if c.refusal != "" {
		return fmt.Sprintf("inbound %q cannot bind %s:%d (%s): %s",
			c.tagA, displayListen(c.listen), c.port, transportTagSuffix(c.shared), c.refusal)
	}
	return fmt.Sprintf("inbounds %q and %q both bind %s:%d (%s)",
		c.tagA, c.tagB, displayListen(c.listen), c.port, transportTagSuffix(c.shared))
}

func unbindableSockets(newCfg, runningCfg *xray.Config) []bindConflict {
	if newCfg == nil {
		return nil
	}
	var conflicts []bindConflict
	for i := range newCfg.InboundConfigs {
		ib := &newCfg.InboundConfigs[i]
		bind := bindAddr{listen: configListen(ib.Listen), v6only: streamV6Only(string(ib.StreamSettings))}
		wanted := configTransports(ib)
		if runningCfg != nil {
			for j := range runningCfg.InboundConfigs {
				running := &runningCfg.InboundConfigs[j]
				runningBind := bindAddr{listen: configListen(running.Listen), v6only: streamV6Only(string(running.StreamSettings))}
				if running.Port == ib.Port && bindAddrOverlaps(bind, runningBind) {
					wanted &^= configTransports(running)
				}
			}
		}
		conflict := bindConflict{tagA: ib.Tag, listen: bind.listen, port: ib.Port}
		for _, transport := range []transportBits{transportTCP, transportUDP} {
			if wanted&transport == 0 {
				continue
			}
			if refusal := bindRefusal(bind, ib.Port, transport, xray.InboundUsesTproxy(ib)); refusal != "" {
				conflict.shared |= transport
				conflict.refusal = refusal
			}
		}
		if conflict.refusal != "" {
			conflicts = append(conflicts, conflict)
		}
	}
	slices.SortFunc(conflicts, func(a, b bindConflict) int {
		return cmp.Or(cmp.Compare(a.port, b.port), cmp.Compare(a.tagA, b.tagA))
	})
	return conflicts
}

func bindRefusal(bind bindAddr, port int, transport transportBits, transparent bool) string {
	host := bind.listen
	if host == "" {
		host = "0.0.0.0"
	}
	suffix := ""
	if bind.v6only {
		suffix = "6"
	}
	address := net.JoinHostPort(host, strconv.Itoa(port))
	listen := net.ListenConfig{Control: coreListenControl}
	var err error
	if transport == transportUDP {
		var conn net.PacketConn
		if conn, err = listen.ListenPacket(context.Background(), "udp"+suffix, address); err == nil {
			_ = conn.Close()
		}
	} else {
		var listener net.Listener
		if listener, err = listen.Listen(context.Background(), "tcp"+suffix, address); err == nil {
			_ = listener.Close()
		}
	}
	switch {
	case errors.Is(err, syscall.EADDRINUSE):
		return "another process holds it"
	case errors.Is(err, syscall.EADDRNOTAVAIL) && !transparent:
		return "this host has no such address"
	case errors.Is(err, syscall.EACCES):
		return "the panel may not bind it"
	}
	return ""
}

func bindConflicts(newCfg, runningCfg *xray.Config) []bindConflict {
	conflicts := rawBindConflicts(newCfg)
	if len(conflicts) == 0 {
		return nil
	}
	excused := runningBindPairs(runningCfg)
	if len(excused) == 0 {
		return conflicts
	}
	kept := make([]bindConflict, 0, len(conflicts))
	for _, c := range conflicts {
		if _, ok := excused[bindPairKey(c)]; !ok {
			kept = append(kept, c)
		}
	}
	return kept
}

func rawBindConflicts(cfg *xray.Config) []bindConflict {
	if cfg == nil {
		return nil
	}
	byPort := make(map[int][]*xray.InboundConfig, len(cfg.InboundConfigs))
	for i := range cfg.InboundConfigs {
		if cfg.InboundConfigs[i].Port > 0 {
			byPort[cfg.InboundConfigs[i].Port] = append(byPort[cfg.InboundConfigs[i].Port], &cfg.InboundConfigs[i])
		}
	}

	var conflicts []bindConflict
	for port, group := range byPort {
		for i := range group {
			for j := i + 1; j < len(group); j++ {
				left, right := group[i], group[j]
				listenLeft, listenRight := configListen(left.Listen), configListen(right.Listen)
				bindLeft := bindAddr{listen: listenLeft, v6only: streamV6Only(string(left.StreamSettings))}
				bindRight := bindAddr{listen: listenRight, v6only: streamV6Only(string(right.StreamSettings))}
				if !bindAddrOverlaps(bindLeft, bindRight) {
					continue
				}
				shared := configTransports(left) & configTransports(right)
				if shared == 0 {
					continue
				}
				conflicts = append(conflicts, bindConflict{
					tagA:    left.Tag,
					tagB:    right.Tag,
					listen:  listenLeft,
					listenB: listenRight,
					port:    port,
					shared:  shared,
				})
			}
		}
	}
	slices.SortFunc(conflicts, func(a, b bindConflict) int {
		return cmp.Or(cmp.Compare(a.port, b.port), cmp.Compare(a.tagA, b.tagA), cmp.Compare(a.tagB, b.tagB))
	})
	return conflicts
}

func runningBindPairs(cfg *xray.Config) map[string]struct{} {
	conflicts := rawBindConflicts(cfg)
	if len(conflicts) == 0 {
		return nil
	}
	pairs := make(map[string]struct{}, len(conflicts))
	for _, c := range conflicts {
		pairs[bindPairKey(c)] = struct{}{}
	}
	return pairs
}

func bindPairKey(c bindConflict) string {
	left, right := c.listen, c.listenB
	if left > right {
		left, right = right, left
	}
	return fmt.Sprintf("%d\x00%s\x00%s\x00%d", c.port, left, right, c.shared)
}

func displayListen(listen string) string {
	if isAnyListen(listen) {
		return "*"
	}
	return listen
}

func configListen(raw json_util.RawMessage) string {
	var listen string
	if len(raw) == 0 || json.Unmarshal(raw, &listen) != nil {
		return ""
	}
	return listen
}

func configTransports(ib *xray.InboundConfig) transportBits {
	if ib.Protocol == "socks" {
		return inboundTransports(model.Mixed, string(ib.StreamSettings), string(ib.Settings))
	}
	return inboundTransports(model.Protocol(ib.Protocol), string(ib.StreamSettings), string(ib.Settings))
}
