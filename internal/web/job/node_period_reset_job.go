package job

import (
	"context"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/logger"
	"github.com/whjacksonli/xmb/v2/internal/web/service"
)

type NodePeriodResetJob struct {
	nodeService    service.NodeService
	settingService service.SettingService
}

func NewNodePeriodResetJob() *NodePeriodResetJob {
	return &NodePeriodResetJob{}
}

func (j *NodePeriodResetJob) Run() {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	now := time.Now()
	if loc, err := j.settingService.GetTimeLocation(); err == nil && loc != nil {
		now = now.In(loc)
	}
	resetCount, restoredCount, err := j.nodeService.ResetDueNodePeriods(ctx, now)
	if err != nil {
		logger.Warning("node_period_reset_job failed:", err)
		return
	}
	if resetCount > 0 || restoredCount > 0 {
		logger.Infof("node_period_reset_job: reset=%d restored=%d", resetCount, restoredCount)
	}
}
