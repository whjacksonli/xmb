package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/xray"
)

type AgentDispatcher interface {
	Call(ctx context.Context, nodeID int, method string, req any, out any) error
	IsOnline(nodeID int) bool
}

type AgentRuntime struct {
	node       *model.Node
	dispatcher AgentDispatcher
}

func NewAgentRuntime(n *model.Node, d AgentDispatcher) *AgentRuntime {
	return &AgentRuntime{
		node:       n,
		dispatcher: d,
	}
}

func (a *AgentRuntime) Name() string {
	return "agent:" + a.node.Name
}

func (a *AgentRuntime) call(ctx context.Context, method string, req any, out any) error {
	if a.dispatcher == nil {
		return errors.New("agent dispatcher not initialized")
	}
	return a.dispatcher.Call(ctx, a.node.Id, method, req, out)
}

func isNonEmptySlice(v any) bool {
	s, ok := v.([]any)
	return ok && len(s) > 0
}

func sanitizeStreamSettingsForRemote(streamSettings string) string {
	if streamSettings == "" {
		return streamSettings
	}
	var stream map[string]any
	if err := json.Unmarshal([]byte(streamSettings), &stream); err != nil {
		return streamSettings
	}
	tlsSettings, ok := stream["tlsSettings"].(map[string]any)
	if !ok {
		return streamSettings
	}
	certificates, ok := tlsSettings["certificates"].([]any)
	if !ok {
		return streamSettings
	}
	changed := false
	for _, cert := range certificates {
		c, ok := cert.(map[string]any)
		if !ok {
			continue
		}
		hasCertFile := c["certificateFile"] != nil && c["certificateFile"] != ""
		hasKeyFile := c["keyFile"] != nil && c["keyFile"] != ""
		hasCertInline := isNonEmptySlice(c["certificate"])
		hasKeyInline := isNonEmptySlice(c["key"])
		if hasCertFile && hasCertInline {
			delete(c, "certificateFile")
			changed = true
		}
		if hasKeyFile && hasKeyInline {
			delete(c, "keyFile")
			changed = true
		}
	}
	if !changed {
		return streamSettings
	}
	out, err := json.Marshal(stream)
	if err != nil {
		return streamSettings
	}
	return string(out)
}

func PrepareInboundStreamForAgent(streamSettings string) string {
	sanitized := sanitizeStreamSettingsForRemote(streamSettings)
	if sanitized == "" {
		return sanitized
	}
	var stream map[string]any
	if err := json.Unmarshal([]byte(sanitized), &stream); err != nil {
		return sanitized
	}
	tlsSettings, ok := stream["tlsSettings"].(map[string]any)
	if !ok {
		return sanitized
	}
	certs, ok := tlsSettings["certificates"].([]any)
	if !ok {
		return sanitized
	}
	changed := false
	for _, entry := range certs {
		certMap, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if isNonEmptySlice(certMap["certificate"]) && isNonEmptySlice(certMap["key"]) {
			continue
		}
		certFile, _ := certMap["certificateFile"].(string)
		keyFile, _ := certMap["keyFile"].(string)
		certFile = strings.TrimSpace(certFile)
		keyFile = strings.TrimSpace(keyFile)
		if certFile == "" || keyFile == "" {
			continue
		}
		certBytes, certErr := os.ReadFile(certFile)
		keyBytes, keyErr := os.ReadFile(keyFile)
		if certErr != nil || keyErr != nil {
			continue
		}
		certLines := splitPEMLines(string(certBytes))
		keyLines := splitPEMLines(string(keyBytes))
		if len(certLines) == 0 || len(keyLines) == 0 {
			continue
		}
		certMap["certificate"] = certLines
		certMap["key"] = keyLines
		delete(certMap, "certificateFile")
		delete(certMap, "keyFile")
		changed = true
	}
	if !changed {
		return sanitized
	}
	out, err := json.Marshal(stream)
	if err != nil {
		return sanitized
	}
	return string(out)
}

func splitPEMLines(pemText string) []string {
	raw := strings.ReplaceAll(strings.TrimSpace(pemText), "\r\n", "\n")
	if raw == "" {
		return nil
	}
	return strings.Split(raw, "\n")
}

func buildAgentInboundConfig(ib *model.Inbound) *xray.InboundConfig {
	clone := *ib
	clone.StreamSettings = PrepareInboundStreamForAgent(clone.StreamSettings)
	return clone.GenXrayInboundConfig()
}

func buildAgentUserMap(c model.Client) map[string]any {
	flow := c.Flow
	if flow == "xtls-rprx-vision-udp443" {
		flow = "xtls-rprx-vision"
	}
	return map[string]any{
		"email":    c.Email,
		"id":       c.ID,
		"security": c.Security,
		"flow":     flow,
		"auth":     c.Auth,
		"password": c.Password,
	}
}

func (a *AgentRuntime) AddInbound(ctx context.Context, ib *model.Inbound) error {
	req := agentproto.InboundMutationRequest{
		Inbound: buildAgentInboundConfig(ib),
	}
	return a.call(ctx, agentproto.MethodAddInbound, req, nil)
}

func (a *AgentRuntime) DelInbound(ctx context.Context, ib *model.Inbound) error {
	return a.call(ctx, agentproto.MethodDelInbound, agentproto.DelInboundRequest{Tag: ib.Tag}, nil)
}

func (a *AgentRuntime) UpdateInbound(ctx context.Context, oldIb, newIb *model.Inbound) error {
	req := agentproto.UpdateInboundRequest{
		OldTag: oldIb.Tag,
		Enable: newIb.Enable,
	}
	if newIb.Enable {
		req.Inbound = buildAgentInboundConfig(newIb)
	}
	return a.call(ctx, agentproto.MethodUpdateInbound, req, nil)
}

func (a *AgentRuntime) AddUser(ctx context.Context, ib *model.Inbound, userMap map[string]any) error {
	return a.call(ctx, agentproto.MethodAddUser, agentproto.AddUserRequest{
		Protocol: string(ib.Protocol),
		Tag:      ib.Tag,
		User:     userMap,
	}, nil)
}

func (a *AgentRuntime) RemoveUser(ctx context.Context, ib *model.Inbound, email string) error {
	if email == "" {
		return nil
	}
	err := a.call(ctx, agentproto.MethodRemoveUser, agentproto.RemoveUserRequest{
		Tag:   ib.Tag,
		Email: email,
	}, nil)
	if err != nil && strings.Contains(err.Error(), "not found") {
		return nil
	}
	return err
}

func (a *AgentRuntime) AddClient(ctx context.Context, ib *model.Inbound, client model.Client) error {
	if !client.Enable {
		return nil
	}
	return a.AddUser(ctx, ib, buildAgentUserMap(client))
}

func (a *AgentRuntime) DeleteUser(ctx context.Context, ib *model.Inbound, email string) error {
	return a.RemoveUser(ctx, ib, email)
}

func (a *AgentRuntime) DeleteClient(context.Context, string) error {
	return nil
}

func (a *AgentRuntime) UpdateUser(ctx context.Context, ib *model.Inbound, oldEmail string, payload model.Client) error {
	req := agentproto.UpdateUserRequest{
		Protocol: string(ib.Protocol),
		Tag:      ib.Tag,
		OldEmail: oldEmail,
		Enable:   payload.Enable,
	}
	if payload.Enable {
		req.User = buildAgentUserMap(payload)
	}
	return a.call(ctx, agentproto.MethodUpdateUser, req, nil)
}

func (a *AgentRuntime) RestartXray(ctx context.Context) error {
	return a.call(ctx, agentproto.MethodRestartXray, struct{}{}, nil)
}

func (a *AgentRuntime) ResetClientTraffic(context.Context, *model.Inbound, string) error {
	return nil
}

func (a *AgentRuntime) ResetInboundTraffic(context.Context, *model.Inbound) error {
	return nil
}

func (a *AgentRuntime) ResetAllTraffics(context.Context) error {
	return nil
}

func (a *AgentRuntime) ListRemoteTags(ctx context.Context) ([]string, error) {
	var out agentproto.ListTagsResult
	if err := a.call(ctx, agentproto.MethodListTags, struct{}{}, &out); err != nil {
		return nil, err
	}
	return out.Tags, nil
}
