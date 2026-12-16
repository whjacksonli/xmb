package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/util/json_util"
	"github.com/whjacksonli/xmb/v2/internal/xray"
)

func (s *XraySupervisor) ApplySyncConfig(req agentproto.SyncConfigRequest) (*agentproto.SyncConfigResult, error) {
	if req.Config == nil {
		return nil, errors.New("sync_config: nil config")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	cleanCfg := stripAPIInbound(req.Config)
	s.setProbesLocked(req.Probes)
	if s.desiredConfig != nil && s.isRunningLocked() && configsSemanticallyEqual(s.desiredConfig, cleanCfg) {
		s.state.AppliedRev = req.ConfigRev
		if s.statePath != "" {
			_ = atomicWriteJSON(s.statePath, s.state, 0o600)
		}
		if bp := lastGoodConfigPath(s.configPath); bp != "" {
			if _, statErr := os.Stat(bp); errors.Is(statErr, os.ErrNotExist) {
				s.saveLastGoodConfigLocked(s.withLocalAPIInbound(cleanCfg))
			}
		}
		return &agentproto.SyncConfigResult{
			AppliedRev:  s.state.AppliedRev,
			InboundTags: s.currentTagsLocked(),
			XrayState:   s.xrayState,
			XrayError:   s.xrayError,
		}, nil
	}

	if err := s.preflightPortsLocked(cleanCfg.InboundConfigs); err != nil {
		return nil, err
	}
	runtimeCfg := s.withLocalAPIInbound(cleanCfg)
	if err := s.checkXrayConfigLocked(runtimeCfg); err != nil {
		return nil, err
	}
	if err := atomicWriteJSON(s.configPath, runtimeCfg, 0o600); err != nil {
		return nil, err
	}

	hotApplied := false
	if s.desiredConfig != nil && s.isRunningLocked() && baseConfigEqualIgnoringFwdRule(s.desiredConfig, cleanCfg) {
		routingChanged := canonicalJSON(s.desiredConfig.RouterConfig) != canonicalJSON(cleanCfg.RouterConfig)
		if err := s.hotApplyInboundsAndRoutingLocked(s.desiredConfig.InboundConfigs, cleanCfg.InboundConfigs, cleanCfg.RouterConfig, routingChanged); err == nil {
			hotApplied = true
		}
	}
	s.desiredConfig = cleanCfg
	if !hotApplied {
		if err := s.restartLocked(); err != nil {
			return nil, err
		}
	}
	s.saveLastGoodConfigLocked(runtimeCfg)
	s.state.AppliedRev = req.ConfigRev
	if s.statePath != "" {
		_ = atomicWriteJSON(s.statePath, s.state, 0o600)
	}
	return &agentproto.SyncConfigResult{
		AppliedRev:  s.state.AppliedRev,
		InboundTags: s.currentTagsLocked(),
		XrayState:   s.xrayState,
		XrayError:   s.xrayError,
	}, nil
}

func (s *XraySupervisor) AddInbound(req agentproto.InboundMutationRequest) (int64, error) {
	if req.Inbound == nil || req.Inbound.Tag == "" {
		return 0, errors.New("add_inbound: missing inbound or tag")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	base := cloneConfig(s.desiredConfig)
	next := make([]xray.InboundConfig, 0, len(base.InboundConfigs)+1)
	for _, ib := range base.InboundConfigs {
		if ib.Tag != req.Inbound.Tag {
			next = append(next, ib)
		}
	}
	next = append(next, *req.Inbound)
	base.InboundConfigs = next
	routingChanged := syncForwardRoutingRule(base)

	if err := s.preflightPortsLocked(base.InboundConfigs); err != nil {
		return 0, err
	}
	runtimeCfg := s.withLocalAPIInbound(base)
	if err := s.checkXrayConfigLocked(runtimeCfg); err != nil {
		return 0, err
	}
	if err := atomicWriteJSON(s.configPath, runtimeCfg, 0o600); err != nil {
		return 0, err
	}

	rawIb, err := json.Marshal(req.Inbound)
	if err != nil {
		return 0, err
	}
	applied := false
	if s.isRunningLocked() {
		err = s.withXrayAPI(func(api *xray.XrayAPI) error {
			if routingChanged && len(base.RouterConfig) > 0 {
				if rErr := api.ApplyRoutingConfig(base.RouterConfig); rErr != nil {
					return rErr
				}
			}
			_ = api.DelInbound(req.Inbound.Tag)
			return api.AddInbound(rawIb)
		})
		applied = err == nil
	}
	s.desiredConfig = base
	if !applied {
		if err := s.restartLocked(); err != nil {
			return 0, err
		}
	}
	s.saveLastGoodConfigLocked(runtimeCfg)
	if req.Probes != nil {
		s.setProbesLocked(*req.Probes)
	}
	if req.ConfigRev > 0 {
		s.state.AppliedRev = req.ConfigRev
	}
	if (req.Probes != nil || req.ConfigRev > 0) && s.statePath != "" {
		_ = atomicWriteJSON(s.statePath, s.state, 0o600)
	}
	return s.state.AppliedRev, nil
}

func (s *XraySupervisor) DelInbound(req agentproto.DelInboundRequest) (int64, error) {
	if req.Tag == "" {
		return s.state.AppliedRev, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	base := cloneConfig(s.desiredConfig)
	next := make([]xray.InboundConfig, 0, len(base.InboundConfigs))
	found := false
	for _, ib := range base.InboundConfigs {
		if ib.Tag == req.Tag {
			found = true
			continue
		}
		next = append(next, ib)
	}
	base.InboundConfigs = next
	routingChanged := syncForwardRoutingRule(base)
	runtimeCfg := s.withLocalAPIInbound(base)
	if err := atomicWriteJSON(s.configPath, runtimeCfg, 0o600); err != nil {
		return 0, err
	}
	if req.Probes != nil {
		s.setProbesLocked(*req.Probes)
	}
	if found && s.isRunningLocked() {
		if err := s.withXrayAPI(func(api *xray.XrayAPI) error {
			if delErr := api.DelInbound(req.Tag); delErr != nil && !strings.Contains(strings.ToLower(delErr.Error()), "not found") {
				return delErr
			}
			if routingChanged && len(base.RouterConfig) > 0 {
				_ = api.ApplyRoutingConfig(base.RouterConfig)
			}
			return nil
		}); err != nil {
			s.desiredConfig = base
			if rErr := s.restartLocked(); rErr != nil {
				return 0, rErr
			}
			s.saveLastGoodConfigLocked(runtimeCfg)
			if req.ConfigRev > 0 {
				s.state.AppliedRev = req.ConfigRev
			}
			if (req.Probes != nil || req.ConfigRev > 0) && s.statePath != "" {
				_ = atomicWriteJSON(s.statePath, s.state, 0o600)
			}
			return s.state.AppliedRev, nil
		}
	}
	s.desiredConfig = base
	s.saveLastGoodConfigLocked(runtimeCfg)
	if req.ConfigRev > 0 {
		s.state.AppliedRev = req.ConfigRev
	}
	if (req.Probes != nil || req.ConfigRev > 0) && s.statePath != "" {
		_ = atomicWriteJSON(s.statePath, s.state, 0o600)
	}
	return s.state.AppliedRev, nil
}

func (s *XraySupervisor) UpdateInbound(req agentproto.UpdateInboundRequest) (int64, error) {
	if !req.Enable {
		return s.DelInbound(agentproto.DelInboundRequest{ConfigRev: req.ConfigRev, Tag: req.OldTag, Probes: req.Probes})
	}
	if req.Inbound == nil {
		return 0, errors.New("update_inbound: missing inbound config")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	base := cloneConfig(s.desiredConfig)
	next := make([]xray.InboundConfig, 0, len(base.InboundConfigs)+1)
	for _, ib := range base.InboundConfigs {
		if ib.Tag == req.OldTag || ib.Tag == req.Inbound.Tag {
			continue
		}
		next = append(next, ib)
	}
	next = append(next, *req.Inbound)
	base.InboundConfigs = next
	routingChanged := syncForwardRoutingRule(base)

	if err := s.preflightPortsLocked(base.InboundConfigs); err != nil {
		return 0, err
	}
	runtimeCfg := s.withLocalAPIInbound(base)
	if err := s.checkXrayConfigLocked(runtimeCfg); err != nil {
		return 0, err
	}
	if err := atomicWriteJSON(s.configPath, runtimeCfg, 0o600); err != nil {
		return 0, err
	}

	rawIb, err := json.Marshal(req.Inbound)
	if err != nil {
		return 0, err
	}
	applied := false
	if s.isRunningLocked() {
		apiErr := s.withXrayAPI(func(api *xray.XrayAPI) error {
			if routingChanged && len(base.RouterConfig) > 0 {
				if rErr := api.ApplyRoutingConfig(base.RouterConfig); rErr != nil {
					return rErr
				}
			}
			if req.OldTag != "" {
				_ = api.DelInbound(req.OldTag)
			}
			if req.Inbound.Tag != req.OldTag {
				_ = api.DelInbound(req.Inbound.Tag)
			}
			return api.AddInbound(rawIb)
		})
		applied = apiErr == nil
	}
	s.desiredConfig = base
	if !applied {
		if err := s.restartLocked(); err != nil {
			return 0, err
		}
	}
	s.saveLastGoodConfigLocked(runtimeCfg)
	if req.Probes != nil {
		s.setProbesLocked(*req.Probes)
	}
	if req.ConfigRev > 0 {
		s.state.AppliedRev = req.ConfigRev
	}
	if (req.Probes != nil || req.ConfigRev > 0) && s.statePath != "" {
		_ = atomicWriteJSON(s.statePath, s.state, 0o600)
	}
	return s.state.AppliedRev, nil
}

func (s *XraySupervisor) AddUser(req agentproto.AddUserRequest) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	email, _ := req.User["email"].(string)
	if req.Tag == "" || email == "" {
		return 0, errors.New("add_user: tag and email are required")
	}
	if err := s.mutateStoredInboundClientLocked(req.Tag, email, req.User); err != nil {
		return 0, err
	}
	if s.isRunningLocked() {
		if err := s.withXrayAPI(func(api *xray.XrayAPI) error {
			_ = api.RemoveUser(req.Tag, email)
			return api.AddUser(req.Protocol, req.Tag, req.User)
		}); err != nil {
			if rErr := s.restartLocked(); rErr != nil {
				return 0, err
			}
		}
	}
	return s.state.AppliedRev, nil
}

func (s *XraySupervisor) RemoveUser(req agentproto.RemoveUserRequest) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if req.Tag == "" || req.Email == "" {
		return s.state.AppliedRev, nil
	}
	if err := s.mutateStoredInboundClientLocked(req.Tag, req.Email, nil); err != nil {
		return 0, err
	}
	if s.isRunningLocked() {
		err := s.withXrayAPI(func(api *xray.XrayAPI) error {
			return api.RemoveUser(req.Tag, req.Email)
		})
		if err != nil && !strings.Contains(strings.ToLower(err.Error()), "not found") {
			_ = s.restartLocked()
		}
	}
	return s.state.AppliedRev, nil
}

func (s *XraySupervisor) UpdateUser(req agentproto.UpdateUserRequest) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if req.OldEmail != "" {
		_ = s.mutateStoredInboundClientLocked(req.Tag, req.OldEmail, nil)
	}
	if req.Enable && req.User != nil {
		newEmail, _ := req.User["email"].(string)
		if newEmail != "" {
			if err := s.mutateStoredInboundClientLocked(req.Tag, newEmail, req.User); err != nil {
				return 0, err
			}
		}
	}
	if s.isRunningLocked() {
		err := s.withXrayAPI(func(api *xray.XrayAPI) error {
			if req.OldEmail != "" {
				if rmErr := api.RemoveUser(req.Tag, req.OldEmail); rmErr != nil && !strings.Contains(strings.ToLower(rmErr.Error()), "not found") {
					return rmErr
				}
			}
			if !req.Enable || req.User == nil {
				return nil
			}
			return api.AddUser(req.Protocol, req.Tag, req.User)
		})
		if err != nil {
			if rErr := s.restartLocked(); rErr != nil {
				return 0, err
			}
		}
	}
	return s.state.AppliedRev, nil
}

func (s *XraySupervisor) DropUsers(req agentproto.DropUsersRequest) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if req.Tag == "" || len(req.Emails) == 0 {
		return s.state.AppliedRev, nil
	}
	wanted := make(map[string]struct{}, len(req.Emails))
	for _, em := range req.Emails {
		if em != "" {
			wanted[em] = struct{}{}
		}
	}
	if len(wanted) == 0 {
		return s.state.AppliedRev, nil
	}

	updatedIb, err := s.removeStoredInboundClientsLocked(req.Tag, wanted)
	if err != nil {
		return 0, err
	}

	if s.isRunningLocked() {
		if req.DropSessions && updatedIb != nil {
			rawIb, mErr := json.Marshal(updatedIb)
			if mErr == nil {
				recycleErr := s.withXrayAPI(func(api *xray.XrayAPI) error {
					_ = api.DelInbound(req.Tag)
					return api.AddInbound(rawIb)
				})
				if recycleErr != nil {
					_ = s.restartLocked()
				}
				return s.state.AppliedRev, nil
			}
		}
		rmErr := s.withXrayAPI(func(api *xray.XrayAPI) error {
			var firstErr error
			for em := range wanted {
				if e := api.RemoveUser(req.Tag, em); e != nil && !strings.Contains(strings.ToLower(e.Error()), "not found") && firstErr == nil {
					firstErr = e
				}
			}
			return firstErr
		})
		if rmErr != nil {
			_ = s.restartLocked()
		}
	}
	return s.state.AppliedRev, nil
}

func (s *XraySupervisor) removeStoredInboundClientsLocked(tag string, emails map[string]struct{}) (*xray.InboundConfig, error) {
	if s.desiredConfig == nil {
		return nil, nil
	}
	base := cloneConfig(s.desiredConfig)
	idx := -1
	for i := range base.InboundConfigs {
		if base.InboundConfigs[i].Tag == tag {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, nil
	}
	ib := &base.InboundConfigs[idx]
	var settings map[string]any
	if err := json.Unmarshal(ib.Settings, &settings); err != nil || settings == nil {
		settings = map[string]any{}
	}
	clients, _ := settings["clients"].([]any)
	filtered := make([]any, 0, len(clients))
	for _, raw := range clients {
		cm, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		em, _ := cm["email"].(string)
		if _, drop := emails[em]; drop {
			continue
		}
		filtered = append(filtered, cm)
	}
	settings["clients"] = filtered
	encoded, err := json.Marshal(settings)
	if err != nil {
		return nil, err
	}
	ib.Settings = json_util.RawMessage(encoded)
	runtimeCfg := s.withLocalAPIInbound(base)
	if err := atomicWriteJSON(s.configPath, runtimeCfg, 0o600); err != nil {
		return nil, err
	}
	s.desiredConfig = base
	cp := *ib
	return &cp, nil
}

type kickTargetEntry struct {
	tag      string
	port     int
	protocol string
	email    string
	user     map[string]any
}

func (s *XraySupervisor) KickUsers(req agentproto.KickUsersRequest) error {
	if len(req.Emails) == 0 {
		return nil
	}
	wanted := make(map[string]struct{}, len(req.Emails))
	for _, em := range req.Emails {
		if em != "" {
			wanted[em] = struct{}{}
		}
	}
	if len(wanted) == 0 {
		return nil
	}

	s.mu.Lock()
	if !s.isRunningLocked() || s.desiredConfig == nil {
		s.mu.Unlock()
		return nil
	}
	targets := collectKickTargetsLocked(s.desiredConfig, wanted)
	s.mu.Unlock()

	if len(targets) == 0 {
		return nil
	}

	_ = s.withXrayAPI(func(api *xray.XrayAPI) error {
		for _, t := range targets {
			_ = api.RemoveUser(t.tag, t.email)
		}
		return nil
	})

	if runtime.GOOS == "linux" && len(req.BannedIPs) > 0 {
		portSet := make(map[int]struct{}, len(targets))
		for _, t := range targets {
			if t.port > 0 {
				portSet[t.port] = struct{}{}
			}
		}
		for _, rawIP := range req.BannedIPs {
			parsed := net.ParseIP(strings.TrimSpace(rawIP))
			if parsed == nil {
				continue
			}
			ipStr := parsed.String()
			for port := range portSet {
				kCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				_ = exec.CommandContext(kCtx, "ss", "-K", fmt.Sprintf("sport = :%d", port), "dst", ipStr).Run()
				cancel()
			}
		}
	}

	time.Sleep(150 * time.Millisecond)

	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.isRunningLocked() || s.desiredConfig == nil {
		return nil
	}
	stillActive := collectKickTargetsLocked(s.desiredConfig, wanted)
	if len(stillActive) == 0 {
		return nil
	}
	return s.withXrayAPI(func(api *xray.XrayAPI) error {
		for _, t := range stillActive {
			_ = api.AddUser(t.protocol, t.tag, t.user)
		}
		return nil
	})
}

func collectKickTargetsLocked(cfg *xray.Config, wanted map[string]struct{}) []kickTargetEntry {
	if cfg == nil {
		return nil
	}
	var out []kickTargetEntry
	for _, ib := range cfg.InboundConfigs {
		if ib.Tag == "" || ib.Tag == "api" {
			continue
		}
		switch ib.Protocol {
		case "vless", "vmess", "trojan", "shadowsocks", "hysteria":
		default:
			continue
		}
		var settings map[string]any
		if json.Unmarshal(ib.Settings, &settings) != nil || settings == nil {
			continue
		}
		cipher, _ := settings["method"].(string)
		clients, _ := settings["clients"].([]any)
		for _, raw := range clients {
			cm, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			em, _ := cm["email"].(string)
			if _, hit := wanted[em]; !hit {
				continue
			}
			userCopy := make(map[string]any, len(cm)+1)
			for k, v := range cm {
				userCopy[k] = v
			}
			if ib.Protocol == "shadowsocks" && cipher != "" {
				userCopy["cipher"] = cipher
			}
			out = append(out, kickTargetEntry{
				tag:      ib.Tag,
				port:     ib.Port,
				protocol: ib.Protocol,
				email:    em,
				user:     userCopy,
			})
		}
	}
	return out
}

func (s *XraySupervisor) mutateStoredInboundClientLocked(tag, email string, replacement map[string]any) error {
	if s.desiredConfig == nil {
		return nil
	}
	base := cloneConfig(s.desiredConfig)
	idx := -1
	for i := range base.InboundConfigs {
		if base.InboundConfigs[i].Tag == tag {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil
	}
	ib := &base.InboundConfigs[idx]
	var settings map[string]any
	if err := json.Unmarshal(ib.Settings, &settings); err != nil || settings == nil {
		settings = map[string]any{}
	}
	clients, _ := settings["clients"].([]any)
	filtered := make([]any, 0, len(clients)+1)
	for _, raw := range clients {
		cm, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		em, _ := cm["email"].(string)
		if em == email {
			continue
		}
		filtered = append(filtered, cm)
	}
	if replacement != nil {
		entry := map[string]any{"email": email}
		for _, k := range []string{"id", "flow", "security", "password", "auth"} {
			if v, ok := replacement[k]; ok && v != "" && v != nil {
				entry[k] = v
			}
		}
		filtered = append(filtered, entry)
	}
	settings["clients"] = filtered
	encoded, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	ib.Settings = json_util.RawMessage(encoded)
	runtimeCfg := s.withLocalAPIInbound(base)
	if err := atomicWriteJSON(s.configPath, runtimeCfg, 0o600); err != nil {
		return err
	}
	s.saveLastGoodConfigLocked(runtimeCfg)
	s.desiredConfig = base
	return nil
}

func (s *XraySupervisor) hotApplyInboundsAndRoutingLocked(oldInbounds, newInbounds []xray.InboundConfig, routerCfg json_util.RawMessage, applyRouting bool) error {
	oldByTag := make(map[string]xray.InboundConfig, len(oldInbounds))
	for _, ib := range oldInbounds {
		if ib.Tag != "" && ib.Tag != "api" {
			oldByTag[ib.Tag] = ib
		}
	}
	newByTag := make(map[string]xray.InboundConfig, len(newInbounds))
	for _, ib := range newInbounds {
		if ib.Tag != "" && ib.Tag != "api" {
			newByTag[ib.Tag] = ib
		}
	}
	return s.withXrayAPI(func(api *xray.XrayAPI) error {
		if applyRouting && len(routerCfg) > 0 {
			if err := api.ApplyRoutingConfig(routerCfg); err != nil {
				return err
			}
		}
		for tag := range oldByTag {
			if _, keep := newByTag[tag]; !keep {
				if err := api.DelInbound(tag); err != nil && !strings.Contains(strings.ToLower(err.Error()), "not found") {
					return err
				}
			}
		}
		for tag, nextIb := range newByTag {
			prevIb, existed := oldByTag[tag]
			if existed && inboundEqual(prevIb, nextIb) {
				continue
			}
			if existed {
				if err := api.DelInbound(tag); err != nil && !strings.Contains(strings.ToLower(err.Error()), "not found") {
					return err
				}
			}
			raw, err := json.Marshal(nextIb)
			if err != nil {
				return err
			}
			if err := api.AddInbound(raw); err != nil {
				return err
			}
		}
		return nil
	})
}
