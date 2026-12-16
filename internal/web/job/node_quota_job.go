package job

import (
	"context"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/logger"
	"github.com/whjacksonli/xmb/v2/internal/web/service"
)

type NodeQuotaJob struct {
	nodeService service.NodeService
}

func NewNodeQuotaJob() *NodeQuotaJob {
	return &NodeQuotaJob{}
}

func (j *NodeQuotaJob) Run() {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	disabled, restored, err := j.nodeService.ReconcileNodeQuotas(ctx)
	if err != nil {
		logger.Warning("node_quota_job failed:", err)
		return
	}
	if disabled > 0 || restored > 0 {
		logger.Infof("node_quota_job: suspended=%d restored=%d", disabled, restored)
	}
}
