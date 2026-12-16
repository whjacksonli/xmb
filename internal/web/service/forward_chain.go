package service

import (
	"strings"

	"gorm.io/gorm"

	"github.com/whjacksonli/xmb/v2/internal/database/model"
)

const maxForwardChainHops = 16

type walkedForwardChain struct {
	Hops                []*model.Forward
	Cycle               bool
	DepthExceeded       bool
	MissingTargetFwdID  int
	TerminalInboundID   int
	TerminalExternalFwd *model.Forward
}

func walkForwardChain(entry *model.Forward, lookup func(id int) *model.Forward) walkedForwardChain {
	var res walkedForwardChain
	if entry == nil {
		return res
	}
	visited := make(map[int]bool, 4)
	curr := entry
	for curr != nil {
		if visited[curr.Id] {
			res.Cycle = true
			break
		}
		if len(res.Hops) > maxForwardChainHops {
			res.DepthExceeded = true
			break
		}
		visited[curr.Id] = true
		res.Hops = append(res.Hops, curr)

		if curr.TargetInboundID != nil && *curr.TargetInboundID > 0 {
			res.TerminalInboundID = *curr.TargetInboundID
			break
		}
		if curr.TargetForwardID != nil && *curr.TargetForwardID > 0 {
			nextID := *curr.TargetForwardID
			if visited[nextID] {
				res.Cycle = true
				break
			}
			if len(res.Hops) >= maxForwardChainHops+1 {
				res.DepthExceeded = true
				break
			}
			var next *model.Forward
			if lookup != nil {
				next = lookup(nextID)
			}
			if next == nil {
				res.MissingTargetFwdID = nextID
				break
			}
			curr = next
			continue
		}
		if strings.TrimSpace(curr.ExternalLink) != "" {
			res.TerminalExternalFwd = curr
		}
		break
	}
	return res
}

func loadMissingForwardChainHops(db *gorm.DB, index map[int]*model.Forward) error {
	if db == nil || len(index) == 0 {
		return nil
	}
	queriedMissing := make(map[int]bool)
	for round := 0; round < maxForwardChainHops; round++ {
		missingSet := make(map[int]struct{})
		for _, r := range index {
			if r == nil || r.TargetForwardID == nil || *r.TargetForwardID <= 0 {
				continue
			}
			nextID := *r.TargetForwardID
			if _, ok := index[nextID]; !ok && !queriedMissing[nextID] {
				missingSet[nextID] = struct{}{}
			}
		}
		if len(missingSet) == 0 {
			return nil
		}
		missingIDs := make([]int, 0, len(missingSet))
		for id := range missingSet {
			queriedMissing[id] = true
			missingIDs = append(missingIDs, id)
		}
		var fetched []model.Forward
		if err := db.Where("id IN ?", missingIDs).Find(&fetched).Error; err != nil {
			return err
		}
		if len(fetched) == 0 {
			return nil
		}
		for i := range fetched {
			item := &fetched[i]
			if _, exists := index[item.Id]; !exists {
				index[item.Id] = item
			}
		}
	}
	return nil
}
