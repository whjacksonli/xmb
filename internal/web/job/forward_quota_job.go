package job

import (
	"context"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/logger"
	"github.com/whjacksonli/xmb/v2/internal/web/service"
)

type ForwardQuotaJob struct {
	forwardService service.ForwardService
}

func NewForwardQuotaJob() *ForwardQuotaJob {
	return &ForwardQuotaJob{}
}

func (j *ForwardQuotaJob) Run() {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	disabled, restored, err := j.forwardService.ReconcileQuotas(ctx)
	if err != nil {
		logger.Warning("forward_quota_job failed:", err)
		return
	}
	if disabled > 0 || restored > 0 {
		logger.Infof("forward_quota_job: auto-disabled=%d restored=%d", disabled, restored)
	}
}
