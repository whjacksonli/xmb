package controller

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/whjacksonli/xmb/v2/internal/web/service"
)

func doNodeJSONRequest(t *testing.T, engine *gin.Engine, method, path string, body io.Reader, chunked bool) hostEnvelope {
	t.Helper()
	req := httptest.NewRequest(method, path, body)
	req.Header.Set("Content-Type", "application/json")
	if chunked {
		req.ContentLength = -1
		req.TransferEncoding = []string{"chunked"}
	}
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("%s %s: status %d body=%s", method, path, w.Code, w.Body.String())
	}
	var env hostEnvelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("%s %s: decode envelope: %v body=%s", method, path, err, w.Body.String())
	}
	return env
}

func TestNodeAgentUpgradeBatchRoutesAndStatus(t *testing.T) {
	newHostTestDB(t)
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	NewNodeController(engine.Group("/panel/api/nodes"))

	nodeSvc := &service.NodeService{}
	provA, err := nodeSvc.CreateAgentNode(service.NodeFormInput{Name: "chunk-a", Address: "a.example.com"}, "panel.example.com:2053", true)
	if err != nil {
		t.Fatalf("CreateAgentNode A: %v", err)
	}
	if _, err := nodeSvc.CreateAgentNode(service.NodeFormInput{Name: "chunk-b", Address: "b.example.com"}, "panel.example.com:2053", true); err != nil {
		t.Fatalf("CreateAgentNode B: %v", err)
	}

	env := doNodeJSONRequest(t, engine, http.MethodGet, "/panel/api/nodes/upgradeAgentsStatus", nil, false)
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

	for _, tc := range []struct {
		name    string
		payload string
		chunked bool
	}{
		{"empty body", "", false},
		{"empty chunked body", "", true},
		{"empty nodeIds", `{"nodeIds":[]}`, false},
		{"invalid zero nodeId", `{"nodeIds":[0]}`, false},
		{"invalid negative nodeId", `{"nodeIds":[-3]}`, true},
		{"malformed json", `{bad`, true},
	} {
		t.Run("reject batch/"+tc.name, func(t *testing.T) {
			res := doNodeJSONRequest(t, engine, http.MethodPost, "/panel/api/nodes/upgradeAgentsBatch", strings.NewReader(tc.payload), tc.chunked)
			if res.Success {
				t.Fatalf("expected %s to fail without dispatching, got obj=%s", tc.name, res.Obj)
			}
		})
	}

	t.Run("chunked batch POST honors selected nodeIds instead of expanding to all nodes", func(t *testing.T) {
		raw, _ := json.Marshal(service.AgentUpgradeBatchRequest{NodeIDs: []int{provA.Node.Id}})
		res := doNodeJSONRequest(t, engine, http.MethodPost, "/panel/api/nodes/upgradeAgentsBatch", io.NopCloser(bytes.NewReader(raw)), true)
		if !res.Success {
			t.Fatalf("chunked batch POST failed: msg=%s", res.Msg)
		}
		var batch service.AgentUpgradeBatchStatus
		if err := json.Unmarshal(res.Obj, &batch); err != nil {
			t.Fatalf("decode batch: %v", err)
		}
		if batch.Total != 1 || len(batch.Items) != 1 || batch.Items[0].NodeID != provA.Node.Id {
			t.Fatalf("chunked POST must only target selected node %d, got total=%d items=%+v", provA.Node.Id, batch.Total, batch.Items)
		}
	})

	for _, tc := range []struct {
		name    string
		payload string
		chunked bool
	}{
		{"empty retry body", "", false},
		{"empty retry chunked body", "", true},
		{"missing batchId", `{}`, false},
		{"blank batchId chunked", `{"batchId":"   "}`, true},
		{"unknown batchId chunked", `{"batchId":"non-existent"}`, true},
	} {
		t.Run("reject retry/"+tc.name, func(t *testing.T) {
			res := doNodeJSONRequest(t, engine, http.MethodPost, "/panel/api/nodes/upgradeAgentsBatch/retry", strings.NewReader(tc.payload), tc.chunked)
			if res.Success {
				t.Fatalf("expected retry %s to fail, got obj=%s", tc.name, res.Obj)
			}
		})
	}
}
