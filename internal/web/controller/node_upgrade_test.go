package controller

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/whjacksonli/xmb/v2/internal/web/service"
)

func TestNodeAgentUpgradeBatchRoutesAndStatus(t *testing.T) {
	newHostTestDB(t)
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	NewNodeController(engine.Group("/panel/api/nodes"))

	req := httptest.NewRequest(http.MethodGet, "/panel/api/nodes/upgradeAgentsStatus", nil)
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET upgradeAgentsStatus: status %d body=%s", w.Code, w.Body.String())
	}
	var env hostEnvelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	if !env.Success {
		t.Fatalf("GET upgradeAgentsStatus failed: msg=%s", env.Msg)
	}
	var status service.AgentUpgradeBatchStatus
	if err := json.Unmarshal(env.Obj, &status); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if status.ConcurrencyLimit <= 0 {
		t.Fatalf("expected positive ConcurrencyLimit, got %d", status.ConcurrencyLimit)
	}

	body, _ := json.Marshal(service.AgentUpgradeBatchRequest{NodeIDs: []int{999999}})
	postReq := httptest.NewRequest(http.MethodPost, "/panel/api/nodes/upgradeAgentsBatch", bytes.NewReader(body))
	postReq.Header.Set("Content-Type", "application/json")
	pw := httptest.NewRecorder()
	engine.ServeHTTP(pw, postReq)
	if pw.Code != http.StatusOK {
		t.Fatalf("POST upgradeAgentsBatch: status %d body=%s", pw.Code, pw.Body.String())
	}

	retryBody, _ := json.Marshal(service.AgentUpgradeBatchRetryRequest{BatchID: "non-existent"})
	retryReq := httptest.NewRequest(http.MethodPost, "/panel/api/nodes/upgradeAgentsBatch/retry", bytes.NewReader(retryBody))
	retryReq.Header.Set("Content-Type", "application/json")
	rw := httptest.NewRecorder()
	engine.ServeHTTP(rw, retryReq)
	if rw.Code != http.StatusOK {
		t.Fatalf("POST upgradeAgentsBatch/retry: status %d body=%s", rw.Code, rw.Body.String())
	}
	var retryEnv hostEnvelope
	if err := json.Unmarshal(rw.Body.Bytes(), &retryEnv); err != nil {
		t.Fatalf("decode retry envelope: %v", err)
	}
	if retryEnv.Success {
		t.Fatal("retrying unknown batch should report success=false")
	}
}
