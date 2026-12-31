package service

import (
	"encoding/base64"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
)

func initInboundFlowsTestDB(t *testing.T) {
	t.Helper()
	dbDir := t.TempDir()
	t.Setenv("XMB_DB_FOLDER", dbDir)
	if err := database.InitDB(filepath.Join(dbDir, "xmb.db")); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })
}

func TestClientPerInboundFlowsAndDefaultIntent(t *testing.T) {
	initInboundFlowsTestDB(t)
	db := database.GetDB()
	localNodeID := database.LocalNodeID()

	const (
		vision        = "xtls-rprx-vision"
		vlessEncKey   = "mlkem768x25519plus.native.0rtt.G3cdPSd1-NnlpTbWNSM5vHsT5VNzWfFzYSKwbUMnV1Y"
		realityTCP    = `{"network":"tcp","security":"reality","realitySettings":{"settings":{"publicKey":"testPubKey123","fingerprint":"chrome"},"serverNames":["www.cloudflare.com"],"shortIds":["a1"]}}`
		realityXHTTP  = `{"network":"xhttp","security":"reality","realitySettings":{"settings":{"publicKey":"testPubKey123","fingerprint":"chrome"},"serverNames":["www.cloudflare.com"],"shortIds":["a1"]},"xhttpSettings":{"path":"/plain"}}`
		vlessEncXHTTP = `{"network":"xhttp","security":"none","xhttpSettings":{"path":"/enc"}}`
	)

	tcpInbound := &model.Inbound{
		UserId:         1,
		NodeID:         &localNodeID,
		Tag:            "vless-tcp-reality",
		Remark:         "TCP-Reality",
		Enable:         true,
		Port:           43101,
		Protocol:       model.VLESS,
		Settings:       `{"clients":[],"decryption":"none","encryption":"none"}`,
		StreamSettings: realityTCP,
	}
	plainXhttpInbound := &model.Inbound{
		UserId:         1,
		NodeID:         &localNodeID,
		Tag:            "vless-xhttp-plain",
		Remark:         "XHTTP-Plain",
		Enable:         true,
		Port:           43102,
		Protocol:       model.VLESS,
		Settings:       `{"clients":[],"decryption":"none","encryption":"none"}`,
		StreamSettings: realityXHTTP,
	}
	encXhttpInbound := &model.Inbound{
		UserId:         1,
		NodeID:         &localNodeID,
		Tag:            "vless-xhttp-enc",
		Remark:         "XHTTP-Enc",
		Enable:         true,
		Port:           43103,
		Protocol:       model.VLESS,
		Settings:       fmt.Sprintf(`{"clients":[],"decryption":%q,"encryption":%q}`, vlessEncKey, vlessEncKey),
		StreamSettings: vlessEncXHTTP,
	}
	for _, ib := range []*model.Inbound{tcpInbound, plainXhttpInbound, encXhttpInbound} {
		if err := db.Create(ib).Error; err != nil {
			t.Fatalf("create inbound %s: %v", ib.Tag, err)
		}
	}

	clientSvc := &ClientService{}
	inboundSvc := &InboundService{}
	subSvc := &SubService{}

	t.Run("create with per-inbound flow overrides keeps vision on tcp and empty on xhttp", func(t *testing.T) {
		_, err := clientSvc.Create(inboundSvc, &ClientCreatePayload{
			Client: model.Client{
				Email:  "multi-transport@x",
				ID:     "11111111-2222-4333-8444-555555555555",
				SubID:  "multiflowsub0001",
				Flow:   vision,
				Enable: true,
			},
			InboundIds: []int{tcpInbound.Id, plainXhttpInbound.Id, encXhttpInbound.Id},
			InboundFlows: map[int]string{
				encXhttpInbound.Id: "",
			},
		})
		if err != nil {
			t.Fatalf("Create failed: %v", err)
		}

		rec, err := clientSvc.GetRecordByEmail(nil, "multi-transport@x")
		if err != nil {
			t.Fatalf("GetRecordByEmail: %v", err)
		}
		flows, err := clientSvc.GetInboundFlowsForRecord(rec.Id)
		if err != nil {
			t.Fatalf("GetInboundFlowsForRecord: %v", err)
		}
		if flows[tcpInbound.Id] != vision {
			t.Fatalf("tcpInbound flow = %q, want %q", flows[tcpInbound.Id], vision)
		}
		if flows[plainXhttpInbound.Id] != "" {
			t.Fatalf("plainXhttpInbound flow = %q, want empty", flows[plainXhttpInbound.Id])
		}
		if flows[encXhttpInbound.Id] != "" {
			t.Fatalf("encXhttpInbound flow = %q, want empty", flows[encXhttpInbound.Id])
		}

		res, err := subSvc.Resolve("multiflowsub0001", "node.example.com:2053")
		if err != nil {
			t.Fatalf("SubService.Resolve: %v", err)
		}
		decoded, err := base64.StdEncoding.DecodeString(res.Body)
		if err != nil {
			t.Fatalf("decode sub body: %v", err)
		}
		lines := strings.Split(strings.TrimSpace(string(decoded)), "\n")
		if len(lines) != 3 {
			t.Fatalf("expected 3 subscription URIs, got %d: %s", len(lines), string(decoded))
		}
		byRemark := make(map[string]string, len(lines))
		for _, line := range lines {
			parts := strings.SplitN(line, "#", 2)
			if len(parts) == 2 {
				byRemark[parts[1]] = line
			}
		}
		if !strings.Contains(byRemark["TCP-Reality"], "flow=xtls-rprx-vision") {
			t.Fatalf("TCP-Reality link missing flow=xtls-rprx-vision: %s", byRemark["TCP-Reality"])
		}
		if strings.Contains(byRemark["XHTTP-Plain"], "flow=") {
			t.Fatalf("XHTTP-Plain link must not contain flow: %s", byRemark["XHTTP-Plain"])
		}
		if strings.Contains(byRemark["XHTTP-Enc"], "flow=") {
			t.Fatalf("XHTTP-Enc link must not contain flow when overridden empty: %s", byRemark["XHTTP-Enc"])
		}
	})

	t.Run("partial update inboundFlows toggles individual flow-capable inbound independently", func(t *testing.T) {
		patchEnableEnc := fmt.Sprintf(`{"inboundFlows":{"%d":%q}}`, encXhttpInbound.Id, vision)
		if _, err := clientSvc.UpdateByEmailJSON(inboundSvc, "multi-transport@x", []byte(patchEnableEnc)); err != nil {
			t.Fatalf("UpdateByEmailJSON enable encXhttp flow: %v", err)
		}
		rec, err := clientSvc.GetRecordByEmail(nil, "multi-transport@x")
		if err != nil {
			t.Fatalf("GetRecordByEmail: %v", err)
		}
		flows, err := clientSvc.GetInboundFlowsForRecord(rec.Id)
		if err != nil {
			t.Fatalf("GetInboundFlowsForRecord: %v", err)
		}
		if flows[tcpInbound.Id] != vision || flows[encXhttpInbound.Id] != vision {
			t.Fatalf("expected both flow-capable inbounds to carry vision, got %+v", flows)
		}

		patchDisableEnc := fmt.Sprintf(`{"inboundFlows":{"%d":""}}`, encXhttpInbound.Id)
		if _, err := clientSvc.UpdateByEmailJSON(inboundSvc, "multi-transport@x", []byte(patchDisableEnc)); err != nil {
			t.Fatalf("UpdateByEmailJSON disable encXhttp flow: %v", err)
		}
		flows, err = clientSvc.GetInboundFlowsForRecord(rec.Id)
		if err != nil {
			t.Fatalf("GetInboundFlowsForRecord after disable: %v", err)
		}
		if flows[tcpInbound.Id] != vision || flows[encXhttpInbound.Id] != "" {
			t.Fatalf("expected tcp vision + encXhttp empty, got %+v", flows)
		}
	})

	t.Run("editing already flow-capable inbound preserves explicit empty per-inbound flow", func(t *testing.T) {
		freshEnc, err := inboundSvc.GetInbound(encXhttpInbound.Id)
		if err != nil {
			t.Fatalf("GetInbound: %v", err)
		}
		editCopy := *freshEnc
		editCopy.Remark = "XHTTP-Enc-Renamed"
		if _, _, err := inboundSvc.UpdateInbound(&editCopy); err != nil {
			t.Fatalf("UpdateInbound: %v", err)
		}
		list, err := clientSvc.ListForInbound(nil, encXhttpInbound.Id)
		if err != nil {
			t.Fatalf("ListForInbound: %v", err)
		}
		for _, c := range list {
			if c.Email == "multi-transport@x" && c.Flow != "" {
				t.Fatalf("expected explicit empty flow preserved on XHTTP-Enc after UpdateInbound, got %q", c.Flow)
			}
		}
	})

	t.Run("xhttp-only and empty-mount clients preserve default vision flow when later attaching tcp", func(t *testing.T) {
		_, err := clientSvc.Create(inboundSvc, &ClientCreatePayload{
			Client: model.Client{
				Email:  "xhttp-first@x",
				ID:     "22222222-3333-4444-8555-666666666666",
				SubID:  "xhttpfirstsub001",
				Flow:   vision,
				Enable: true,
			},
			InboundIds: []int{plainXhttpInbound.Id},
		})
		if err != nil {
			t.Fatalf("Create xhttp-first: %v", err)
		}
		rec, err := clientSvc.GetRecordByEmail(nil, "xhttp-first@x")
		if err != nil {
			t.Fatalf("GetRecordByEmail: %v", err)
		}
		intended, err := clientSvc.IntendedFlow(nil, rec)
		if err != nil {
			t.Fatalf("IntendedFlow: %v", err)
		}
		if intended != vision {
			t.Fatalf("IntendedFlow after plain-XHTTP-only create = %q, want %q", intended, vision)
		}

		if _, err := clientSvc.AttachWithFlows(inboundSvc, rec.Id, []int{tcpInbound.Id, encXhttpInbound.Id}, map[int]string{encXhttpInbound.Id: ""}); err != nil {
			t.Fatalf("AttachWithFlows: %v", err)
		}
		flows, err := clientSvc.GetInboundFlowsForRecord(rec.Id)
		if err != nil {
			t.Fatalf("GetInboundFlowsForRecord: %v", err)
		}
		if flows[tcpInbound.Id] != vision || flows[plainXhttpInbound.Id] != "" || flows[encXhttpInbound.Id] != "" {
			t.Fatalf("unexpected flows after attach: %+v", flows)
		}

		_, err = clientSvc.Create(inboundSvc, &ClientCreatePayload{
			Client: model.Client{
				Email:  "empty-first@x",
				ID:     "33333333-4444-4555-8666-777777777777",
				SubID:  "emptyfirstsub001",
				Flow:   vision,
				Enable: true,
			},
			InboundIds: nil,
		})
		if err != nil {
			t.Fatalf("Create empty-first: %v", err)
		}
		emptyRec, err := clientSvc.GetRecordByEmail(nil, "empty-first@x")
		if err != nil {
			t.Fatalf("GetRecordByEmail empty-first: %v", err)
		}
		if _, err := clientSvc.Attach(inboundSvc, emptyRec.Id, []int{tcpInbound.Id, plainXhttpInbound.Id}); err != nil {
			t.Fatalf("Attach empty-first: %v", err)
		}
		emptyFlows, err := clientSvc.GetInboundFlowsForRecord(emptyRec.Id)
		if err != nil {
			t.Fatalf("GetInboundFlowsForRecord empty-first: %v", err)
		}
		if emptyFlows[tcpInbound.Id] != vision || emptyFlows[plainXhttpInbound.Id] != "" {
			t.Fatalf("unexpected flows for empty-first after attach: %+v", emptyFlows)
		}
	})
}
