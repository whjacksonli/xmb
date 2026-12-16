package service

import (
	"strings"
	"testing"

	"github.com/whjacksonli/xmb/v2/internal/database/model"
)

func settingsHoldUUID(t *testing.T, inboundSvc *InboundService, inboundId int, uuid string) bool {
	t.Helper()
	ib, err := inboundSvc.GetInbound(inboundId)
	if err != nil {
		t.Fatalf("GetInbound %d: %v", inboundId, err)
	}
	return strings.Contains(ib.Settings, uuid)
}

func TestCreateRepeatKeepsExistingUUID(t *testing.T) {
	setupBulkDB(t)
	svc := &ClientService{}
	inboundSvc := &InboundService{}

	ibA := mkInbound(t, 21001, model.VLESS, `{"clients":[]}`)
	ibB := mkInbound(t, 21002, model.VLESS, `{"clients":[]}`)

	const originalUUID = "aaaaaaaa-1111-2222-3333-444444444444"
	if _, err := svc.Create(inboundSvc, &ClientCreatePayload{
		Client:     model.Client{Email: "repeat@x", ID: originalUUID, SubID: "sub-repeat", Enable: true},
		InboundIds: []int{ibA.Id},
	}); err != nil {
		t.Fatalf("first Create: %v", err)
	}
	if rec := lookupClientRecord(t, "repeat@x"); rec.UUID != originalUUID {
		t.Fatalf("record UUID after first Create = %q, want %q", rec.UUID, originalUUID)
	}

	if _, err := svc.Create(inboundSvc, &ClientCreatePayload{
		Client:     model.Client{Email: "repeat@x", SubID: "sub-repeat", Enable: true},
		InboundIds: []int{ibB.Id},
	}); err != nil {
		t.Fatalf("repeat Create: %v", err)
	}

	if rec := lookupClientRecord(t, "repeat@x"); rec.UUID != originalUUID {
		t.Fatalf("record UUID after repeat Create = %q, want %q", rec.UUID, originalUUID)
	}
	if !settingsHoldUUID(t, inboundSvc, ibA.Id, originalUUID) {
		t.Fatalf("inbound A settings lost the original UUID")
	}
	if !settingsHoldUUID(t, inboundSvc, ibB.Id, originalUUID) {
		t.Fatalf("inbound B settings did not reuse the original UUID")
	}
}

func TestCreateWithoutInboundsPersistsBareClientRecord(t *testing.T) {
	setupBulkDB(t)
	svc := &ClientService{}
	inboundSvc := &InboundService{}

	needRestart, err := svc.Create(inboundSvc, &ClientCreatePayload{
		Client:     model.Client{Email: "unattached@x", SubID: "sub-unattached01", Enable: true},
		InboundIds: []int{},
	})
	if err != nil {
		t.Fatalf("Create without inbounds failed: %v", err)
	}
	if needRestart {
		t.Fatalf("expected needRestart=false when creating user without inbounds")
	}
	rec := lookupClientRecord(t, "unattached@x")
	if rec.UUID == "" || rec.Password == "" || rec.SubID != "sub-unattached01" {
		t.Fatalf("expected credentials and subId populated on bare ClientRecord, got %+v", rec)
	}

	if _, dupErr := svc.Create(inboundSvc, &ClientCreatePayload{
		Client:     model.Client{Email: "unattached@x", SubID: "sub-unattached02", Enable: true},
		InboundIds: nil,
	}); dupErr == nil {
		t.Fatalf("expected duplicate email on bare Create to fail")
	}

	ib := mkInbound(t, 21003, model.VLESS, `{"clients":[]}`)
	if _, attErr := svc.AttachByEmail(inboundSvc, "unattached@x", []int{ib.Id}); attErr != nil {
		t.Fatalf("AttachByEmail after bare Create failed: %v", attErr)
	}
	if !settingsHoldUUID(t, inboundSvc, ib.Id, rec.UUID) {
		t.Fatalf("expected attached inbound to carry bare client's UUID %s", rec.UUID)
	}
}
