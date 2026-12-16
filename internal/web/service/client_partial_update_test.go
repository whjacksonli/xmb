package service

import (
	"testing"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
)

func TestClientPartialUpdatePreservesOmittedAndClearsExplicitFields(t *testing.T) {
	setupBulkDB(t)
	svc := &ClientService{}
	record := &model.ClientRecord{Email: "partial@x", UUID: "11111111-1111-1111-1111-111111111111", Password: "keep-password", Auth: "keep-auth", Enable: true, TotalGB: 1024, ExpiryTime: time.Now().Add(time.Hour).UnixMilli(), LimitIP: 3, Comment: "before", Reverse: `{"tag":"reverse-test"}`}
	if err := database.GetDB().Create(record).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateByEmailJSON(&InboundService{}, record.Email, []byte(`{"comment":"after"}`)); err != nil {
		t.Fatal(err)
	}
	got, err := svc.GetRecordByEmail(nil, record.Email)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Enable || got.TotalGB != 1024 || got.ExpiryTime != record.ExpiryTime || got.LimitIP != 3 || got.UUID != record.UUID || got.Password != record.Password || got.Auth != record.Auth || got.Reverse != record.Reverse || got.Comment != "after" {
		t.Fatalf("omitted fields changed: %+v", got)
	}
	if _, err := svc.UpdateByEmailJSON(&InboundService{}, record.Email, []byte(`{"totalGB":0,"expiryTime":0,"limitIp":0,"reverse":null,"comment":"","enable":false}`)); err != nil {
		t.Fatal(err)
	}
	got, err = svc.GetRecordByEmail(nil, record.Email)
	if err != nil {
		t.Fatal(err)
	}
	if got.Enable || got.TotalGB != 0 || got.ExpiryTime != 0 || got.LimitIP != 0 || got.Reverse != "" || got.Comment != "" || !got.ManualDisabled {
		t.Fatalf("explicit empty fields were ignored: %+v", got)
	}
}

func TestClientPartialUpdateRejectsNonObjects(t *testing.T) {
	for _, body := range []string{`null`, `[]`, `"value"`, `{`} {
		if _, err := (&ClientService{}).UpdateByEmailJSON(&InboundService{}, "unused@x", []byte(body)); err == nil {
			t.Fatalf("accepted non-object %s", body)
		}
	}
}

func TestClientPartialUpdatePreservesFlowsAuthExpiryAndUnattachedSubOrder(t *testing.T) {
	setupBulkDB(t)
	db := database.GetDB()
	svc := &ClientService{}
	inboundSvc := &InboundService{}

	t.Run("attached client comment edit preserves credentials independent auth inbound flows exact expiry and external links", func(t *testing.T) {
		exactExpiry := time.Date(2027, 5, 10, 14, 23, 17, 456000000, time.UTC).UnixMilli()
		exactQuota := int64(1234567890)
		baseClient := model.Client{
			Email:      "keep-all@x",
			ID:         "11111111-2222-3333-4444-555555555555",
			Password:   "keep-ss-password",
			Auth:       "independent-hy2-auth",
			SubID:      "keepsub123456789",
			Flow:       "xtls-rprx-vision",
			TotalGB:    exactQuota,
			ExpiryTime: exactExpiry,
			Enable:     true,
			Comment:    "initial-remark",
		}

		ibVision := &model.Inbound{
			UserId:         1,
			Tag:            "ib-vision",
			Enable:         true,
			Port:           20443,
			Protocol:       model.VLESS,
			Settings:       clientsSettings(t, []model.Client{baseClient}),
			StreamSettings: `{"network":"tcp","security":"reality"}`,
		}
		xhttpClient := baseClient
		xhttpClient.Flow = ""
		ibXhttp := &model.Inbound{
			UserId:         1,
			Tag:            "ib-xhttp",
			Enable:         true,
			Port:           20844,
			Protocol:       model.VLESS,
			Settings:       clientsSettings(t, []model.Client{xhttpClient}),
			StreamSettings: `{"network":"xhttp","security":"reality"}`,
		}
		if err := db.Create(ibVision).Error; err != nil {
			t.Fatalf("create ibVision: %v", err)
		}
		if err := db.Create(ibXhttp).Error; err != nil {
			t.Fatalf("create ibXhttp: %v", err)
		}
		if err := svc.SyncInbound(nil, ibVision.Id, []model.Client{baseClient}); err != nil {
			t.Fatalf("sync ibVision: %v", err)
		}
		if err := svc.SyncInbound(nil, ibXhttp.Id, []model.Client{xhttpClient}); err != nil {
			t.Fatalf("sync ibXhttp: %v", err)
		}
		rec, err := svc.GetRecordByEmail(nil, baseClient.Email)
		if err != nil {
			t.Fatalf("GetRecordByEmail: %v", err)
		}
		if err := db.Model(&model.ClientRecord{}).Where("id = ?", rec.Id).Update("auth", "independent-hy2-auth").Error; err != nil {
			t.Fatalf("seed independent auth: %v", err)
		}
		if err := svc.SetExternalLinksForRecord(rec.Id, []ExternalLinkInput{
			{Kind: "link", Value: "vless://11111111-2222-3333-4444-555555555555@example.com:443?security=none#ExtOne", Remark: "ExtOne"},
		}); err != nil {
			t.Fatalf("SetExternalLinksForRecord: %v", err)
		}

		if nr, err := svc.UpdateByEmailJSON(inboundSvc, baseClient.Email, []byte(`{}`)); err != nil || nr {
			t.Fatalf("empty partial update should be no-op, got nr=%v err=%v", nr, err)
		}

		if _, err := svc.UpdateByEmailJSON(inboundSvc, baseClient.Email, []byte(`{"comment":"only-remark-changed"}`)); err != nil {
			t.Fatalf("UpdateByEmailJSON comment: %v", err)
		}

		after, err := svc.GetRecordByEmail(nil, baseClient.Email)
		if err != nil {
			t.Fatalf("GetRecordByEmail after: %v", err)
		}
		if after.Comment != "only-remark-changed" {
			t.Fatalf("expected updated comment, got %q", after.Comment)
		}
		if after.UUID != baseClient.ID || after.Password != baseClient.Password || after.Auth != "independent-hy2-auth" {
			t.Fatalf("credentials mutated: uuid=%q pw=%q auth=%q", after.UUID, after.Password, after.Auth)
		}
		if after.ExpiryTime != exactExpiry || after.TotalGB != exactQuota {
			t.Fatalf("expiry or quota mutated: expiry=%d (want %d) quota=%d (want %d)", after.ExpiryTime, exactExpiry, after.TotalGB, exactQuota)
		}

		flows, err := inboundFlowOverrides(after.Id)
		if err != nil {
			t.Fatalf("inboundFlowOverrides: %v", err)
		}
		if flows[ibVision.Id] != "xtls-rprx-vision" || flows[ibXhttp.Id] != "" {
			t.Fatalf("per-inbound flow overrides mutated: %+v", flows)
		}

		links, err := svc.GetExternalLinksForRecord(after.Id)
		if err != nil {
			t.Fatalf("GetExternalLinksForRecord: %v", err)
		}
		if len(links) != 1 || links[0].Remark != "ExtOne" {
			t.Fatalf("external links mutated: %+v", links)
		}
	})

	t.Run("unattached client update preserves sub_item_order", func(t *testing.T) {
		wantOrder := `["fwd:12","ext:deadbeef1234"]`
		unattached := &model.ClientRecord{
			Email:        "unattached-order@x",
			SubID:        "unattachedsub123",
			UUID:         "22222222-3333-4444-5555-666666666666",
			Password:     "unattached-pw",
			Auth:         "unattached-auth",
			Enable:       true,
			Comment:      "old",
			SubItemOrder: wantOrder,
		}
		if err := db.Create(unattached).Error; err != nil {
			t.Fatalf("create unattached client: %v", err)
		}

		if _, err := svc.UpdateByEmailJSON(inboundSvc, unattached.Email, []byte(`{"comment":"new-unattached-comment"}`)); err != nil {
			t.Fatalf("UpdateByEmailJSON unattached: %v", err)
		}

		after, err := svc.GetRecordByEmail(nil, unattached.Email)
		if err != nil {
			t.Fatalf("GetRecordByEmail unattached: %v", err)
		}
		if after.Comment != "new-unattached-comment" {
			t.Fatalf("expected updated comment, got %q", after.Comment)
		}
		if after.SubItemOrder != wantOrder {
			t.Fatalf("expected sub_item_order %q preserved, got %q", wantOrder, after.SubItemOrder)
		}
		if after.UUID != unattached.UUID || after.Password != unattached.Password || after.Auth != unattached.Auth {
			t.Fatalf("unattached credentials mutated: %+v", after)
		}
	})
}
