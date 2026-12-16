package service

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/nftfw"
)

func setupNodeFirewallTestDB(t *testing.T) {
	t.Helper()
	if err := database.InitDB(filepath.Join(t.TempDir(), "x-ui.db")); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() {
		localFwMgrMu.Lock()
		if localFwMgr != nil {
			localFwMgr.Stop()
			localFwMgr = nil
		}
		localFwMgrMu.Unlock()
		_ = database.CloseDB()
	})
}

func TestNodeFirewallRulesetGenerationAndCustomRuleCRUD(t *testing.T) {
	setupNodeFirewallTestDB(t)
	db := database.GetDB()
	nodeSvc := &NodeService{}

	prov, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:    "sg-landing-1",
		Address: "sg1.example.com",
		Role:    "landing",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("CreateAgentNode: %v", err)
	}
	nodeID := prov.Node.Id

	vlessIb := model.Inbound{
		NodeID:   &nodeID,
		Tag:      "n-vless-443",
		Port:     443,
		Protocol: model.VLESS,
		Enable:   true,
	}
	hyIb := model.Inbound{
		NodeID:   &nodeID,
		Tag:      "n-hy2-8443",
		Port:     8443,
		Protocol: model.Hysteria,
		Enable:   true,
	}
	if err := db.Create(&vlessIb).Error; err != nil {
		t.Fatalf("create vless inbound: %v", err)
	}
	if err := db.Create(&hyIb).Error; err != nil {
		t.Fatalf("create hysteria inbound: %v", err)
	}

	r1, err := nodeSvc.AddFirewallRule(nodeID, FirewallRuleInput{
		Action:   "accept",
		Proto:    "tcp",
		PortFrom: 9000,
		PortTo:   9010,
		Source:   "198.51.100.0/24",
		Remark:   "监控采集",
	})
	if err != nil {
		t.Fatalf("AddFirewallRule r1: %v", err)
	}
	r2, err := nodeSvc.AddFirewallRule(nodeID, FirewallRuleInput{
		Action:   "drop",
		Proto:    "udp",
		PortFrom: 1900,
		PortTo:   1900,
		Remark:   "屏蔽 SSDP",
	})
	if err != nil {
		t.Fatalf("AddFirewallRule r2: %v", err)
	}

	if err := nodeSvc.ReorderFirewallRules(nodeID, []int{r2.Id, r1.Id}); err != nil {
		t.Fatalf("ReorderFirewallRules: %v", err)
	}

	en := true
	sshPort := 22022
	if _, err := nodeSvc.UpdateNodeFirewallSettings(nodeID, NodeFirewallSettingsInput{
		FwEnabled: &en,
		FwSshPort: &sshPort,
	}); err != nil {
		t.Fatalf("UpdateNodeFirewallSettings: %v", err)
	}

	view, err := nodeSvc.GetNodeFirewallView(context.Background(), nodeID)
	if err != nil {
		t.Fatalf("GetNodeFirewallView: %v", err)
	}
	if !view.Offline {
		t.Fatalf("expected offline=true for unconnected agent node")
	}
	for _, want := range []string{
		"tcp dport 22022 accept",
		"tcp dport 443 accept",
		"udp dport 8443 accept",
		"udp dport 1900 drop",
		"ip saddr 198.51.100.0/24 tcp dport 9000-9010 accept",
	} {
		if !strings.Contains(view.DesiredRuleset, want) {
			t.Errorf("DesiredRuleset missing %q:\n%s", want, view.DesiredRuleset)
		}
	}

	sshOff := false
	if _, err := nodeSvc.UpdateNodeFirewallSettings(nodeID, NodeFirewallSettingsInput{
		FwSshEnabled: &sshOff,
	}); err != nil {
		t.Fatalf("disable ssh protection: %v", err)
	}
	viewNoSSH, err := nodeSvc.GetNodeFirewallView(context.Background(), nodeID)
	if err != nil {
		t.Fatalf("GetNodeFirewallView after ssh off: %v", err)
	}
	if strings.Contains(viewNoSSH.DesiredRuleset, "tcp dport 22022 accept") {
		t.Fatalf("expected SSH port to be omitted when FwSshEnabled=false:\n%s", viewNoSSH.DesiredRuleset)
	}
}

func TestLocalNodeUFWTakeoverAndConfirmFlow(t *testing.T) {
	setupNodeFirewallTestDB(t)
	nodeSvc := &NodeService{}
	localID := database.LocalNodeID()

	localFwMgrMu.Lock()
	localFwMgr = nftfw.NewManager(t.TempDir(), func(confirmedEnabled bool, confirmedHash string) {
		_ = database.GetDB().Model(&model.Node{}).Where("id = ?", localID).Updates(map[string]any{
			"fw_enabled":      confirmedEnabled,
			"fw_applied_hash": confirmedHash,
		}).Error
	})
	mgr := localFwMgr
	localFwMgrMu.Unlock()

	ufwDisabled := false
	mgr.SetHooksForTest(
		func(_ context.Context, name string, args ...string) (string, error) {
			if name == "ufw" && len(args) >= 1 && args[0] == "status" {
				if ufwDisabled {
					return "Status: inactive\n", nil
				}
				return "Status: active\n\n[ 1] 22/tcp ALLOW IN Anywhere\n[ 2] 51820/udp ALLOW IN Anywhere\n", nil
			}
			if name == "ufw" && len(args) >= 2 && args[1] == "disable" {
				ufwDisabled = true
				return "Firewall stopped and disabled on system startup\n", nil
			}
			return "", nil
		},
		func(file string) (string, error) {
			if file == "nft" || file == "ufw" {
				return "/usr/sbin/" + file, nil
			}
			return "", os.ErrNotExist
		},
	)

	en := true
	if _, err := nodeSvc.UpdateNodeFirewallSettings(localID, NodeFirewallSettingsInput{FwEnabled: &en}); err != nil {
		t.Fatalf("enable draft: %v", err)
	}
	if _, err := nodeSvc.ApplyNodeFirewall(context.Background(), localID, 60, false); err == nil {
		t.Fatalf("expected ApplyNodeFirewall without takeover to fail while UFW is active")
	}

	appRes, err := nodeSvc.TakeoverNodeUFW(context.Background(), localID, 60)
	if err != nil {
		t.Fatalf("TakeoverNodeUFW: %v", err)
	}
	if !ufwDisabled {
		t.Fatalf("expected UFW to be disabled during takeover")
	}
	if !appRes.OK || appRes.RollbackDeadline <= 0 {
		t.Fatalf("expected active confirmation deadline after takeover, got %+v", appRes)
	}

	imported, err := nodeSvc.ListNodeFirewallRules(localID)
	if err != nil {
		t.Fatalf("ListNodeFirewallRules: %v", err)
	}
	if len(imported) != 1 || imported[0].PortFrom != 51820 || imported[0].Proto != "udp" {
		t.Fatalf("expected 51820/udp imported (and 22/tcp deduplicated against SSH), got %+v", imported)
	}

	if _, err := nodeSvc.ConfirmNodeFirewall(context.Background(), localID, appRes.AppliedHash); err != nil {
		t.Fatalf("ConfirmNodeFirewall: %v", err)
	}

	afterView, err := nodeSvc.GetNodeFirewallView(context.Background(), localID)
	if err != nil {
		t.Fatalf("GetNodeFirewallView after confirm: %v", err)
	}
	if afterView.Pending || afterView.HasDiff {
		t.Fatalf("expected confirmed view with Pending=false and HasDiff=false, got Pending=%v HasDiff=%v", afterView.Pending, afterView.HasDiff)
	}
}

func TestAgentSSHPortAutoDetectRespectsCustomOverride(t *testing.T) {
	setupNodeFirewallTestDB(t)
	nodeSvc := &NodeService{}

	prov, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:    "zouter",
		Address: "zouter.example.com",
		Role:    "landing",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("CreateAgentNode: %v", err)
	}
	nodeID := prov.Node.Id

	nodeSvc.HandleAgentHello(context.Background(), nodeID, "203.0.113.55", 18, agentproto.HelloPayload{
		NodeGuid:        "guid-zouter",
		AgentVersion:    "2.0.0",
		XrayState:       "running",
		FirewallBackend: "nftables",
		SSHPort:         22282,
	})

	afterHello, err := nodeSvc.GetById(nodeID)
	if err != nil {
		t.Fatalf("GetById after hello: %v", err)
	}
	if afterHello.FwSshPort != 22282 || afterHello.FwSshPortCustom {
		t.Fatalf("expected auto-detected FwSshPort=22282 with FwSshPortCustom=false, got port=%d custom=%v", afterHello.FwSshPort, afterHello.FwSshPortCustom)
	}

	customPort := 33022
	if _, err := nodeSvc.UpdateNodeFirewallSettings(nodeID, NodeFirewallSettingsInput{
		FwSshPort: &customPort,
	}); err != nil {
		t.Fatalf("UpdateNodeFirewallSettings: %v", err)
	}

	nodeSvc.HandleAgentHeartbeat(context.Background(), nodeID, "203.0.113.55", 19, agentproto.HeartbeatPayload{
		NodeGuid:        "guid-zouter",
		AgentVersion:    "2.0.0",
		XrayState:       "running",
		FirewallBackend: "nftables",
		SSHPort:         22282,
	})

	afterHB, err := nodeSvc.GetById(nodeID)
	if err != nil {
		t.Fatalf("GetById after heartbeat: %v", err)
	}
	if afterHB.FwSshPort != 33022 || !afterHB.FwSshPortCustom {
		t.Fatalf("expected manual FwSshPort=33022 preserved over heartbeat, got port=%d custom=%v", afterHB.FwSshPort, afterHB.FwSshPortCustom)
	}
}

func TestFirewallThreeGroupPortMutualExclusionAndUFWFiltering(t *testing.T) {
	setupNodeFirewallTestDB(t)
	db := database.GetDB()
	nodeSvc := &NodeService{}

	prov, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:    "zouter",
		Address: "zouter.example.com",
		Role:    "both",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("CreateAgentNode: %v", err)
	}
	nodeID := prov.Node.Id

	sshPort := 20223
	en := true
	if _, err := nodeSvc.UpdateNodeFirewallSettings(nodeID, NodeFirewallSettingsInput{
		FwEnabled: &en,
		FwSshPort: &sshPort,
	}); err != nil {
		t.Fatalf("UpdateNodeFirewallSettings: %v", err)
	}

	ibOnAuto := model.Inbound{
		NodeID:   &nodeID,
		Tag:      "n-vless-30001",
		Port:     30001,
		Protocol: model.VLESS,
		Enable:   true,
	}
	ibCollidingSSH := model.Inbound{
		NodeID:   &nodeID,
		Tag:      "n-dup-ssh",
		Port:     20223,
		Protocol: model.VLESS,
		Enable:   true,
	}
	if err := db.Create(&ibOnAuto).Error; err != nil {
		t.Fatalf("create auto inbound: %v", err)
	}
	if err := db.Create(&ibCollidingSSH).Error; err != nil {
		t.Fatalf("create colliding inbound: %v", err)
	}

	if _, err := nodeSvc.AddFirewallRule(nodeID, FirewallRuleInput{
		Action:   "accept",
		Proto:    "tcp",
		PortFrom: 20223,
		PortTo:   20223,
	}); err == nil || !strings.Contains(err.Error(), "保护组") {
		t.Fatalf("expected custom rule on safety port 20223 rejected, got %v", err)
	}

	if _, err := nodeSvc.AddFirewallRule(nodeID, FirewallRuleInput{
		Action:   "accept",
		Proto:    "tcp",
		PortFrom: 30000,
		PortTo:   30005,
	}); err == nil || !strings.Contains(err.Error(), "自动关联组") {
		t.Fatalf("expected custom rule overlapping auto port 30001 rejected, got %v", err)
	}

	legacyDup := model.FirewallRule{
		NodeID:    nodeID,
		Action:    "accept",
		Proto:     "tcp",
		PortFrom:  20223,
		PortTo:    20223,
		Enable:    true,
		SortOrder: 1,
	}
	if err := db.Create(&legacyDup).Error; err != nil {
		t.Fatalf("seed legacy dup rule: %v", err)
	}

	if _, err := nodeSvc.UpdateFirewallRule(nodeID, legacyDup.Id, FirewallRuleInput{
		Action:   "drop",
		Proto:    "tcp",
		PortFrom: 8080,
		PortTo:   8080,
	}); err == nil || !strings.Contains(err.Error(), "保护组") {
		t.Fatalf("expected updating legacy safety-port custom rule rejected, got %v", err)
	}

	view, err := nodeSvc.GetNodeFirewallView(context.Background(), nodeID)
	if err != nil {
		t.Fatalf("GetNodeFirewallView: %v", err)
	}
	for _, ar := range view.AutoRules {
		if ar.PortFrom == 20223 {
			t.Fatalf("expected safety port 20223 excluded from autoRules, got %+v", view.AutoRules)
		}
	}
	if len(view.CustomRules) != 0 {
		t.Fatalf("expected conflicting legacy custom rule filtered out of view.CustomRules, got %+v", view.CustomRules)
	}
	if strings.Count(view.DesiredRuleset, "20223") != 1 {
		t.Fatalf("expected port 20223 emitted once by safety group only:\n%s", view.DesiredRuleset)
	}
}

func TestHysteriaUDPHopAutoFirewallAndProtocolAwareExclusion(t *testing.T) {
	setupNodeFirewallTestDB(t)
	db := database.GetDB()
	nodeSvc := &NodeService{}

	prov, err := nodeSvc.CreateAgentNode(NodeFormInput{
		Name:    "hy2-node",
		Address: "hy2.example.com",
		Role:    "landing",
	}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("CreateAgentNode: %v", err)
	}
	nodeID := prov.Node.Id

	sshPort := 22282
	en := true
	if _, err := nodeSvc.UpdateNodeFirewallSettings(nodeID, NodeFirewallSettingsInput{
		FwEnabled: &en,
		FwSshPort: &sshPort,
	}); err != nil {
		t.Fatalf("UpdateNodeFirewallSettings: %v", err)
	}

	hyIb := model.Inbound{
		NodeID:         &nodeID,
		Tag:            "n-hy2-8443",
		Remark:         "JP-Hy2",
		Port:           8443,
		Protocol:       model.Hysteria,
		Enable:         true,
		StreamSettings: `{"network":"hysteria","security":"tls","finalmask":{"quicParams":{"congestion":"bbr","bbrProfile":"standard","udpHop":{"ports":"20000-50000","interval":"5-10"}}}}`,
	}
	if err := db.Create(&hyIb).Error; err != nil {
		t.Fatalf("create hysteria inbound: %v", err)
	}

	if _, err := nodeSvc.AddFirewallRule(nodeID, FirewallRuleInput{
		Action:   "accept",
		Proto:    "tcp",
		PortFrom: 25000,
		PortTo:   25000,
		Remark:   "TCP Web 服务不受 UDP Hop 冲突影响",
	}); err != nil {
		t.Fatalf("expected TCP custom rule on 25000 to coexist with UDP Hop 20000-50000, got: %v", err)
	}

	if _, err := nodeSvc.AddFirewallRule(nodeID, FirewallRuleInput{
		Action:   "accept",
		Proto:    "udp",
		PortFrom: 25000,
		PortTo:   25000,
	}); err == nil || !strings.Contains(err.Error(), "自动关联组") {
		t.Fatalf("expected UDP custom rule overlapping UDP Hop 20000-50000 rejected, got: %v", err)
	}

	if _, err := nodeSvc.AddFirewallRule(nodeID, FirewallRuleInput{
		Action:   "accept",
		Proto:    "both",
		PortFrom: 30000,
		PortTo:   30000,
	}); err == nil || !strings.Contains(err.Error(), "自动关联组") {
		t.Fatalf("expected TCP+UDP custom rule overlapping UDP Hop 20000-50000 rejected, got: %v", err)
	}

	view, err := nodeSvc.GetNodeFirewallView(context.Background(), nodeID)
	if err != nil {
		t.Fatalf("GetNodeFirewallView: %v", err)
	}
	for _, want := range []string{
		"tcp dport 22282 accept",
		"udp dport 8443 accept",
		"udp dport 20000-50000 accept",
		"tcp dport 25000 accept",
		"chain prerouting {",
		"udp dport 20000-50000 redirect to :8443",
	} {
		if !strings.Contains(view.DesiredRuleset, want) {
			t.Errorf("DesiredRuleset missing %q:\n%s", want, view.DesiredRuleset)
		}
	}
}
