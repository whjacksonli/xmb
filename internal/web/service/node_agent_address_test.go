package service

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whjacksonli/xmb/v2/internal/agentproto"
	"github.com/whjacksonli/xmb/v2/internal/database"
)

func TestCreateAgentNodeAllowsEmptyAddressAndBackfillsOnHello(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "x-ui.db")); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })
	nodeSvc := &NodeService{}

	prov, err := nodeSvc.CreateAgentNode(NodeFormInput{Name: "auto-ip", Role: "landing"}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("CreateAgentNode with empty address: %v", err)
	}
	if prov.Node.Address != "" || prov.Node.PublicHost != "" {
		t.Fatalf("expected empty address and publicHost, got %q / %q", prov.Node.Address, prov.Node.PublicHost)
	}

	nodeSvc.HandleAgentHello(context.Background(), prov.Node.Id, "203.0.113.77", 10, agentproto.HelloPayload{AgentVersion: "2.0.3"})
	got, err := nodeSvc.GetById(prov.Node.Id)
	if err != nil {
		t.Fatalf("GetById: %v", err)
	}
	if got.Address != "203.0.113.77" || got.PublicHost != "203.0.113.77" {
		t.Fatalf("expected address and publicHost backfilled to 203.0.113.77, got %q / %q", got.Address, got.PublicHost)
	}

	_, err = nodeSvc.CreateAgentNode(NodeFormInput{Name: "bad-host", Address: "bad host!"}, "panel.example.com:2053", true)
	if err == nil || strings.TrimSpace(err.Error()) != `invalid host "bad host!"` {
		t.Fatalf("expected invalid host error, got %v", err)
	}
}
