package service

import (
	"path/filepath"
	"testing"

	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
)

func TestLocalMasterNodeMigrationAndProtection(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "x-ui.db")
	if err := database.InitDB(dbPath); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })

	localID := database.LocalNodeID()
	if localID <= 0 {
		t.Fatalf("expected positive LocalNodeID, got %d", localID)
	}

	db := database.GetDB()
	ib := &model.Inbound{
		Tag:            "legacy-null-node",
		Enable:         true,
		Port:           8443,
		Protocol:       model.VLESS,
		Settings:       `{"clients":[]}`,
		StreamSettings: `{"network":"tcp"}`,
		NodeID:         nil,
	}
	if err := db.Create(ib).Error; err != nil {
		t.Fatalf("create legacy inbound: %v", err)
	}
	if err := database.CloseDB(); err != nil {
		t.Fatalf("CloseDB before reopen: %v", err)
	}
	if err := database.InitDB(dbPath); err != nil {
		t.Fatalf("re-InitDB: %v", err)
	}

	var migrated model.Inbound
	if err := database.GetDB().Where("id = ?", ib.Id).First(&migrated).Error; err != nil {
		t.Fatalf("reload inbound: %v", err)
	}
	if migrated.NodeID == nil || *migrated.NodeID != localID {
		t.Fatalf("expected migrated inbound NodeID = %d, got %v", localID, migrated.NodeID)
	}

	svc := NodeService{}
	nodes, err := svc.GetAll()
	if err != nil {
		t.Fatalf("GetAll: %v", err)
	}
	if len(nodes) == 0 || !nodes[0].IsLocal() || nodes[0].Name != "主控" {
		t.Fatalf("expected first node to be local 主控, got %+v", nodes)
	}
	if nodes[0].InboundCount != 1 {
		t.Errorf("expected local InboundCount = 1, got %d", nodes[0].InboundCount)
	}

	if err := svc.Delete(localID); err == nil {
		t.Fatal("expected Delete on local master node to fail")
	}
	if err := svc.SetEnable(localID, false); err == nil {
		t.Fatal("expected disabling local master node to fail")
	}
}
