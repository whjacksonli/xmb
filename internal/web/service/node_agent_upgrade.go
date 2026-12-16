package service

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/config"
	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/logger"
	"github.com/whjacksonli/xmb/v2/internal/util/common"
	"github.com/whjacksonli/xmb/v2/internal/web/agenthub"
)

const (
	AgentUpgradeStateUpgrading   = "upgrading"
	AgentUpgradeStateRestarting  = "restarting"
	AgentUpgradeStateFailed      = "failed"
	AgentUpgradeStateUnsupported = "unsupported"

	agentUpgradeRPCTimeout     = 6 * time.Minute
	agentUpgradeStaleAfter     = 10 * time.Minute
	agentUpgradeUnsupportedMsg = "该 Agent 版本过旧，不支持远程升级，请在被控 VPS 上重跑一次安装命令"
)

var (
	agentSemverRegex     = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)$`)
	agentUpgradeInflight sync.Map
	masterAgentTagFunc   = defaultMasterAgentReleaseTag
)

func defaultMasterAgentReleaseTag() (string, bool) {
	if config.IsDevBuild() {
		return "", false
	}
	v := strings.TrimSpace(config.GetBaseVersion())
	if !agentSemverRegex.MatchString(v) {
		return "", false
	}
	return "v" + strings.TrimPrefix(v, "v"), true
}

func MasterAgentReleaseTag() (string, bool) {
	return masterAgentTagFunc()
}

func parseAgentSemver(v string) ([3]int, bool) {
	var out [3]int
	m := agentSemverRegex.FindStringSubmatch(strings.TrimSpace(v))
	if m == nil {
		return out, false
	}
	for i := range 3 {
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

func compareAgentSemver(a, b string) (int, bool) {
	pa, okA := parseAgentSemver(a)
	pb, okB := parseAgentSemver(b)
	if !okA || !okB {
		return 0, false
	}
	for i := range 3 {
		if pa[i] < pb[i] {
			return -1, true
		}
		if pa[i] > pb[i] {
			return 1, true
		}
	}
	return 0, true
}

func agentAutoUpgradeTarget(agentVersion string) (string, bool) {
	tag, ok := MasterAgentReleaseTag()
	if !ok {
		return "", false
	}
	cmp, ok := compareAgentSemver(agentVersion, tag)
	if !ok || cmp >= 0 {
		return "", false
	}
	return tag, true
}

func agentVersionMatchesTag(agentVersion, tag string) bool {
	return tag != "" && strings.TrimPrefix(strings.TrimSpace(agentVersion), "v") == strings.TrimPrefix(tag, "v")
}

func (s *NodeService) setAgentUpgradeState(nodeID int, state, target, errMsg string) {
	updates := map[string]any{
		"agent_upgrade_state":  state,
		"agent_upgrade_target": target,
		"agent_upgrade_error":  errMsg,
		"agent_upgrade_at":     time.Now().Unix(),
	}
	if err := database.GetDB().Model(model.Node{}).Where("id = ?", nodeID).Updates(updates).Error; err != nil {
		logger.Warningf("agent upgrade: failed to persist state for node %d: %v", nodeID, err)
	}
}

func buildUpgradeAgentRequest(tag string) agentproto.UpgradeAgentRequest {
	req := agentproto.UpgradeAgentRequest{Version: tag}
	if customRepo, ok := config.GetCustomRepository(); ok {
		req.Repo = customRepo
	}
	return req
}

func (s *NodeService) UpgradeAgent(ctx context.Context, nodeID int) (*model.Node, error) {
	node, err := s.GetById(nodeID)
	if err != nil {
		return nil, err
	}
	if node.IsLocal() {
		return nil, common.NewError("主控本机节点随面板一起升级，请使用面板升级入口")
	}
	if node.IsExternal() {
		return nil, common.NewError("自定义前置机不安装 Agent，不支持远程升级")
	}
	tag, ok := MasterAgentReleaseTag()
	if !ok {
		return nil, common.NewError("主控为开发版构建，无法确定被控端目标版本，请在被控 VPS 上使用安装命令加 --dev 手动更新")
	}
	if agentVersionMatchesTag(node.AgentVersion, tag) {
		return nil, common.NewError("Agent 已是最新版本", strings.TrimPrefix(tag, "v"))
	}
	hub := agenthub.GetGlobal()
	if hub == nil || !hub.IsOnline(nodeID) {
		return nil, common.NewError("node agent is offline")
	}
	if _, busy := agentUpgradeInflight.LoadOrStore(nodeID, struct{}{}); busy {
		return nil, common.NewError("Agent 正在升级中，请稍候")
	}
	defer agentUpgradeInflight.Delete(nodeID)

	target := strings.TrimPrefix(tag, "v")
	s.setAgentUpgradeState(nodeID, AgentUpgradeStateUpgrading, target, "")
	s.BroadcastNodesIfConnected()

	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, agentUpgradeRPCTimeout)
		defer cancel()
	}
	var res agentproto.UpgradeAgentResult
	callErr := hub.Call(ctx, nodeID, agentproto.MethodUpgradeAgent, buildUpgradeAgentRequest(tag), &res)
	switch {
	case callErr != nil && strings.Contains(callErr.Error(), "unsupported method"):
		s.setAgentUpgradeState(nodeID, AgentUpgradeStateUnsupported, target, agentUpgradeUnsupportedMsg)
		callErr = common.NewError(agentUpgradeUnsupportedMsg)
	case callErr != nil:
		s.setAgentUpgradeState(nodeID, AgentUpgradeStateFailed, target, callErr.Error())
	case res.Restarting:
		s.setAgentUpgradeState(nodeID, AgentUpgradeStateRestarting, target, "")
	default:
		s.setAgentUpgradeState(nodeID, "", "", "")
	}
	s.BroadcastNodesIfConnected()
	if callErr != nil {
		return nil, callErr
	}
	updated, err := s.GetById(nodeID)
	if err != nil {
		return nil, err
	}
	if updated.InboundTags == nil {
		updated.InboundTags = []string{}
	}
	return updated, nil
}

func (s *NodeService) reconcileAgentUpgradeOnHello(nodeID int, hello agentproto.HelloPayload) {
	var row model.Node
	err := database.GetDB().Model(model.Node{}).
		Select("id", "enable", "mode", "agent_token_hash", "agent_upgrade_state", "agent_upgrade_target", "agent_upgrade_at").
		Where("id = ?", nodeID).
		First(&row).Error
	if err != nil {
		return
	}
	_, inflight := agentUpgradeInflight.Load(nodeID)
	state := row.AgentUpgradeState
	switch {
	case state != "" && agentVersionMatchesTag(hello.AgentVersion, row.AgentUpgradeTarget):
		s.setAgentUpgradeState(nodeID, "", "", "")
		state = ""
	case hello.UpgradeError != "" && state != AgentUpgradeStateFailed:
		s.setAgentUpgradeState(nodeID, AgentUpgradeStateFailed, row.AgentUpgradeTarget, hello.UpgradeError)
		state = AgentUpgradeStateFailed
	case state == AgentUpgradeStateRestarting:
		s.setAgentUpgradeState(nodeID, AgentUpgradeStateFailed, row.AgentUpgradeTarget, "Agent 重启后仍为 "+hello.AgentVersion+"，升级未生效")
		state = AgentUpgradeStateFailed
	case state == AgentUpgradeStateUpgrading && !inflight && time.Since(time.Unix(row.AgentUpgradeAt, 0)) > agentUpgradeStaleAfter:
		s.setAgentUpgradeState(nodeID, AgentUpgradeStateFailed, row.AgentUpgradeTarget, "升级超时未完成")
		state = AgentUpgradeStateFailed
	}

	if inflight || !row.Enable || !row.IsAgent() {
		return
	}
	target, need := agentAutoUpgradeTarget(hello.AgentVersion)
	if !need {
		return
	}
	targetVersion := strings.TrimPrefix(target, "v")
	if state == AgentUpgradeStateUpgrading || state == AgentUpgradeStateRestarting {
		return
	}
	if (state == AgentUpgradeStateFailed || state == AgentUpgradeStateUnsupported) && row.AgentUpgradeTarget == targetVersion {
		return
	}
	enabled, err := (&SettingService{}).GetAgentAutoUpgrade()
	if err != nil || !enabled {
		return
	}
	hub := agenthub.GetGlobal()
	if hub == nil || !hub.IsOnline(nodeID) {
		return
	}
	go func() {
		if _, upErr := s.UpgradeAgent(context.Background(), nodeID); upErr != nil {
			logger.Warningf("agent upgrade: auto upgrade of node %d to %s failed: %v", nodeID, target, upErr)
		}
	}()
}
