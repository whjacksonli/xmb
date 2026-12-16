package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/config"
	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/util/common"
	"github.com/whjacksonli/xmb/v2/internal/util/netsafe"
	"github.com/whjacksonli/xmb/v2/internal/web/agenthub"
)

func resolveAgentInstallScriptURL() string {
	return "https://raw.githubusercontent.com/" + config.GetRepository() + "/main/install-agent.sh"
}

func buildAgentInstallCommandPrefix() string {
	bashCmd := "sudo bash -s --"
	if customRepo, ok := config.GetCustomRepository(); ok {
		bashCmd = "sudo env XMB_REPO=" + shellSingleQuote(customRepo) + " bash -s --"
	}
	return fmt.Sprintf("curl -fsSL %s | %s", resolveAgentInstallScriptURL(), bashCmd)
}

func (s *NodeService) buildProvisionResult(n *model.Node, plainToken string, reqHost string, reqTLS bool) *AgentNodeProvisionResult {
	masterKey, _ := (&SettingService{}).GetMasterPublicKey()
	mode, primary, fallbacks := s.ResolveAgentEndpoints(reqHost, reqTLS)
	tok := plainToken
	if tok == "" {
		tok = "<NODE_TOKEN>"
	}
	cmd := fmt.Sprintf("%s --master %s --token %s",
		buildAgentInstallCommandPrefix(),
		shellSingleQuote(primary.MasterURL),
		shellSingleQuote(tok),
	)
	if masterKey != "" {
		cmd += " --master-key " + shellSingleQuote(masterKey)
	}
	if primary.CertSha256 != "" {
		cmd += " --pin " + shellSingleQuote(primary.CertSha256)
	} else {
		cmd += " --no-pin"
	}
	if primary.InsecureSkipTLSVerify {
		cmd += " --insecure-tls"
	}
	for _, fb := range fallbacks {
		cmd += " --fallback-master " + shellSingleQuote(fb.MasterURL)
		if fb.CertSha256 != "" {
			cmd += " --fallback-pin " + shellSingleQuote(fb.CertSha256)
		} else {
			cmd += " --fallback-no-pin"
		}
		if fb.InsecureSkipTLSVerify {
			cmd += " --fallback-insecure-tls"
		}
	}
	return &AgentNodeProvisionResult{
		Node:                  n,
		NodeToken:             plainToken,
		MasterWsUrl:           primary.MasterURL,
		MasterPublicKey:       masterKey,
		CertSha256:            primary.CertSha256,
		InsecureSkipTLSVerify: primary.InsecureSkipTLSVerify,
		InstallCommand:        cmd,
		ConnectMode:           mode,
		UsePin:                primary.CertSha256 != "",
		Fallbacks:             fallbacks,
	}
}

func shellSingleQuote(val string) string {
	return "'" + strings.ReplaceAll(val, "'", "'\\''") + "'"
}

func (s *NodeService) ResolveAgentEndpoints(reqHost string, reqTLS bool) (string, agentproto.MasterEndpoint, []agentproto.MasterEndpoint) {
	settings := SettingService{}
	mode, _ := settings.GetAgentConnectMode()
	publicBaseURL, _ := settings.GetPublicBaseURL()
	agentDirectHost, _ := settings.GetAgentDirectHost()
	webDomain, _ := settings.GetWebDomain()
	panelPort, _ := settings.GetPort()
	certFile, _ := settings.GetCertFile()
	keyFile, _ := settings.GetKeyFile()
	basePath, _ := settings.GetBasePath()
	agentPath, _ := settings.GetAgentPath()

	prefix := normalizeBasePath(basePath)
	hasCert := strings.TrimSpace(certFile) != "" && strings.TrimSpace(keyFile) != ""
	masterKey, _ := settings.GetMasterPublicKey()
	fallbackPin := ""
	if masterKey == "" {
		fallbackPin = s.readMasterCertPin()
	}

	var cdnEp agentproto.MasterEndpoint
	var cdnHost string
	hasCDN := false
	if parsedBase, err := url.Parse(strings.TrimSpace(publicBaseURL)); err == nil &&
		(parsedBase.Scheme == "http" || parsedBase.Scheme == "https") &&
		parsedBase.Host != "" &&
		parsedBase.Hostname() != "" {
		wsScheme := "ws"
		if strings.EqualFold(parsedBase.Scheme, "https") {
			wsScheme = "wss"
		}
		cdnEp = agentproto.MasterEndpoint{
			MasterURL:  fmt.Sprintf("%s://%s%s%s/ws", wsScheme, parsedBase.Host, prefix, agentPath),
			CertSha256: "",
		}
		cdnHost = strings.ToLower(strings.TrimSpace(parsedBase.Hostname()))
		hasCDN = true
	}

	directScheme := "ws"
	if hasCert || reqTLS {
		directScheme = "wss"
	}
	directHostCandidate := strings.TrimSpace(agentDirectHost)
	if directHostCandidate == "" {
		directHostCandidate = strings.TrimSpace(webDomain)
	}
	directHostPort := strings.TrimSpace(reqHost)
	if directHostCandidate != "" {
		if normHost, err := netsafe.NormalizeHost(directHostCandidate); err == nil && normHost != "" {
			if panelPort > 0 && !isDefaultPortForWSScheme(directScheme, panelPort) {
				directHostPort = net.JoinHostPort(normHost, strconv.Itoa(panelPort))
			} else {
				directHostPort = normHost
			}
		}
	}
	if directHostPort == "" {
		if panelPort > 0 {
			directHostPort = net.JoinHostPort("127.0.0.1", strconv.Itoa(panelPort))
		} else {
			directHostPort = "127.0.0.1:2053"
		}
	}
	directEp := agentproto.MasterEndpoint{
		MasterURL:             fmt.Sprintf("%s://%s%s%s/ws", directScheme, directHostPort, prefix, agentPath),
		CertSha256:            fallbackPin,
		InsecureSkipTLSVerify: directScheme == "wss" && masterKey != "" && directNeedsInsecureTLS(certFile, directHostPort),
	}

	hasExplicitDirectForCDN := false
	if strings.TrimSpace(agentDirectHost) != "" {
		hasExplicitDirectForCDN = true
	} else if wd := strings.TrimSpace(webDomain); wd != "" && cdnHost != "" {
		if normWD, err := netsafe.NormalizeHost(wd); err == nil && normWD != "" && !strings.EqualFold(normWD, cdnHost) {
			hasExplicitDirectForCDN = true
		}
	}

	if mode == "cdn" && hasCDN {
		var fallbacks []agentproto.MasterEndpoint
		if hasExplicitDirectForCDN && !sameMasterEndpoint(directEp, cdnEp) {
			fallbacks = []agentproto.MasterEndpoint{directEp}
		}
		return "cdn", cdnEp, fallbacks
	}

	var fallbacks []agentproto.MasterEndpoint
	if hasCDN && !sameMasterEndpoint(cdnEp, directEp) {
		fallbacks = []agentproto.MasterEndpoint{cdnEp}
	}
	return "direct", directEp, fallbacks
}

func sameMasterEndpoint(a, b agentproto.MasterEndpoint) bool {
	return a.MasterURL == b.MasterURL &&
		a.CertSha256 == b.CertSha256 &&
		a.InsecureSkipTLSVerify == b.InsecureSkipTLSVerify
}

func directNeedsInsecureTLS(certFile string, directHost string) bool {
	trimmedCert := strings.TrimSpace(certFile)
	if trimmedCert == "" {
		return false
	}
	host := strings.TrimSpace(directHost)
	if host == "" {
		return true
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if net.ParseIP(host) != nil {
		return true
	}
	raw, err := os.ReadFile(trimmedCert)
	if err != nil {
		return true
	}
	var certs []*x509.Certificate
	rest := raw
	for len(rest) > 0 {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		cert, parseErr := x509.ParseCertificate(block.Bytes)
		if parseErr != nil {
			return true
		}
		certs = append(certs, cert)
	}
	if len(certs) == 0 {
		return true
	}
	leaf := certs[0]
	if err := leaf.VerifyHostname(host); err != nil {
		return true
	}
	if bytes.Equal(leaf.RawIssuer, leaf.RawSubject) {
		return true
	}
	intermediates := x509.NewCertPool()
	for _, c := range certs[1:] {
		intermediates.AddCert(c)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{
		DNSName:       host,
		Intermediates: intermediates,
	}); err != nil {
		return true
	}
	return false
}

func isDefaultPortForWSScheme(scheme string, port int) bool {
	return (scheme == "wss" && port == 443) || (scheme == "ws" && port == 80)
}

func (s *NodeService) readMasterCertPin() string {
	settings := SettingService{}
	certFile, err := settings.GetCertFile()
	if err != nil || strings.TrimSpace(certFile) == "" {
		return ""
	}
	raw, err := os.ReadFile(certFile)
	if err != nil {
		return ""
	}
	block, _ := pem.Decode(raw)
	if block == nil || block.Type != "CERTIFICATE" {
		return ""
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(cert.Raw)
	return base64.StdEncoding.EncodeToString(sum[:])
}

const (
	agentEndpointUnsupportedMsg = "该 Agent 版本过旧，不支持在线切换接入地址，请在被控 VPS 上重跑一次安装命令"
	agentEndpointNeeds209Msg    = "当前接入地址启用了 Ed25519 主机密钥与跳过 TLS 域名校验，该节点 Agent 版本低于 2.0.9，请先点击「升级 Agent」升至 2.0.9+ 后再同步接入地址"
)

func endpointRequiresInsecureMasterKey(req agentproto.UpdateMasterEndpointsRequest) bool {
	if strings.TrimSpace(req.MasterKey) == "" {
		return false
	}
	if req.InsecureSkipTLSVerify {
		return true
	}
	for _, fb := range req.Fallbacks {
		if fb.InsecureSkipTLSVerify {
			return true
		}
	}
	return false
}

func isAgentVersionBelow209(agentVersion string) bool {
	trimmed := strings.TrimSpace(agentVersion)
	if trimmed == "" {
		return true
	}
	if strings.HasPrefix(trimmed, "dev+") || trimmed == "dev" {
		return false
	}
	cmp, ok := compareAgentSemver(trimmed, "2.0.9")
	return ok && cmp < 0
}

func (s *NodeService) UpdateAgentMasterEndpoints(ctx context.Context, nodeID int, reqHost string, reqTLS bool) (*model.Node, error) {
	node, err := s.GetById(nodeID)
	if err != nil {
		return nil, err
	}
	if node.IsLocal() || node.IsExternal() {
		return nil, common.NewError("该节点类型不支持下发 Agent 接入地址")
	}
	hub := agenthub.GetGlobal()
	if hub == nil || !hub.IsOnline(nodeID) {
		return nil, common.NewError("node agent is offline")
	}

	masterKey, _ := (&SettingService{}).GetMasterPublicKey()
	_, primary, fallbacks := s.ResolveAgentEndpoints(reqHost, reqTLS)
	req := agentproto.UpdateMasterEndpointsRequest{
		MasterURL:             primary.MasterURL,
		CertSha256:            primary.CertSha256,
		MasterKey:             masterKey,
		InsecureSkipTLSVerify: primary.InsecureSkipTLSVerify,
		Fallbacks:             fallbacks,
	}
	db := database.GetDB()
	if endpointRequiresInsecureMasterKey(req) && isAgentVersionBelow209(node.AgentVersion) {
		_ = db.Model(model.Node{}).Where("id = ?", nodeID).Updates(map[string]any{
			"endpoint_sync_state": "upgrade_required",
			"endpoint_sync_error": agentEndpointNeeds209Msg,
		}).Error
		s.BroadcastNodesIfConnected()
		return nil, common.NewError(agentEndpointNeeds209Msg)
	}

	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 25*time.Second)
		defer cancel()
	}

	var res agentproto.UpdateMasterEndpointsResult
	callErr := hub.Call(ctx, nodeID, agentproto.MethodUpdateMasterEndpoints, req, &res)
	switch {
	case callErr != nil && strings.Contains(callErr.Error(), "unsupported method"):
		_ = db.Model(model.Node{}).Where("id = ?", nodeID).Updates(map[string]any{
			"endpoint_sync_state": "unsupported",
			"endpoint_sync_error": agentEndpointUnsupportedMsg,
		}).Error
		s.BroadcastNodesIfConnected()
		return nil, common.NewError(agentEndpointUnsupportedMsg)
	case callErr != nil:
		_ = db.Model(model.Node{}).Where("id = ?", nodeID).Updates(map[string]any{
			"endpoint_sync_state": "failed",
			"endpoint_sync_error": callErr.Error(),
		}).Error
		s.BroadcastNodesIfConnected()
		return nil, callErr
	default:
		updates := map[string]any{
			"endpoint_sync_state": "",
			"endpoint_sync_error": "",
		}
		if strings.TrimSpace(res.ActiveMasterURL) != "" {
			updates["active_master_url"] = strings.TrimSpace(res.ActiveMasterURL)
		}
		_ = db.Model(model.Node{}).Where("id = ?", nodeID).Updates(updates).Error
	}

	updated, getErr := s.GetById(nodeID)
	if getErr != nil {
		return nil, getErr
	}
	if updated.InboundTags == nil {
		updated.InboundTags = []string{}
	}
	s.BroadcastNodesIfConnected()
	return updated, nil
}

func (s *NodeService) UpdateAllOnlineAgentsMasterEndpoints(ctx context.Context, reqHost string, reqTLS bool) (*AgentEndpointsBatchResult, error) {
	nodes, err := s.GetAll()
	if err != nil {
		return nil, err
	}
	hub := agenthub.GetGlobal()
	result := &AgentEndpointsBatchResult{
		Items: make([]AgentEndpointsBatchItem, 0),
	}
	for _, n := range nodes {
		if n == nil || !n.IsAgent() {
			continue
		}
		if !n.Enable || hub == nil || !hub.IsOnline(n.Id) {
			result.Offline++
			result.Items = append(result.Items, AgentEndpointsBatchItem{
				NodeID:   n.Id,
				NodeName: n.Name,
				Status:   "offline",
			})
			continue
		}
		callCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		_, callErr := s.UpdateAgentMasterEndpoints(callCtx, n.Id, reqHost, reqTLS)
		cancel()
		switch {
		case callErr == nil:
			result.Updated++
			result.Items = append(result.Items, AgentEndpointsBatchItem{
				NodeID:   n.Id,
				NodeName: n.Name,
				Status:   "updated",
			})
		case strings.Contains(callErr.Error(), "重跑一次安装命令"):
			result.Unsupported++
			result.Items = append(result.Items, AgentEndpointsBatchItem{
				NodeID:   n.Id,
				NodeName: n.Name,
				Status:   "unsupported",
				Error:    callErr.Error(),
			})
		default:
			result.Failed++
			result.Items = append(result.Items, AgentEndpointsBatchItem{
				NodeID:   n.Id,
				NodeName: n.Name,
				Status:   "failed",
				Error:    callErr.Error(),
			})
		}
	}
	return result, nil
}
