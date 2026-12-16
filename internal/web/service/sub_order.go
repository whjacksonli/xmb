package service

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"gorm.io/gorm"

	"github.com/whjacksonli/xmb/v2/internal/database"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/util/common"
)

func externalLinkItemKey(raw string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(raw)))
	return "ext:" + hex.EncodeToString(sum[:6])
}

func parseStoredSubItemOrder(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	var keys []string
	if err := json.Unmarshal([]byte(trimmed), &keys); err != nil {
		return nil
	}
	out := make([]string, 0, len(keys))
	seen := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, k)
	}
	return out
}

func encodeForwardGlobalSortRank(rank int) int {
	if rank <= 1 {
		return model.ForwardExplicitFirstSortIndex
	}
	return rank
}

func resolveForwardGlobalSort(stored int) (int, int, bool) {
	if stored == model.ForwardExplicitFirstSortIndex {
		return 1, -1, true
	}
	if stored > 1 {
		return stored, 0, true
	}
	return 0, 0, false
}

func (s *SubService) SaveOrderByEmail(email string, in SubOrderSaveInput) error {
	clean := strings.TrimSpace(email)
	if clean == "" {
		return common.NewError("用户标识不能为空")
	}
	rec, err := (&ClientService{}).GetRecordByEmail(nil, clean)
	if err != nil {
		return err
	}
	deduped := make([]string, 0, len(in.Keys))
	seen := make(map[string]struct{}, len(in.Keys))
	for _, k := range in.Keys {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		deduped = append(deduped, k)
	}
	orderJSON := ""
	if len(deduped) > 0 {
		raw, mErr := json.Marshal(deduped)
		if mErr != nil {
			return mErr
		}
		orderJSON = string(raw)
	}

	db := database.GetDB()
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.ClientRecord{}).Where("id = ?", rec.Id).Update("sub_item_order", orderJSON).Error; err != nil {
			return err
		}
		if !in.ApplyGlobal || len(deduped) == 0 {
			return nil
		}
		var extRows []model.ClientExternalLink
		if err := tx.Where("client_id = ? AND kind = ?", rec.Id, model.ExternalLinkKindLink).Find(&extRows).Error; err != nil {
			return err
		}
		extIDByKey := make(map[string]int, len(extRows))
		for _, row := range extRows {
			extIDByKey[externalLinkItemKey(row.Value)] = row.Id
		}

		globalRank := 0
		extRank := 0
		for _, k := range deduped {
			if after, ok := strings.CutPrefix(k, "ib:"); ok {
				ibID, convErr := strconv.Atoi(after)
				if convErr == nil && ibID > 0 {
					globalRank++
					if uErr := tx.Model(&model.Inbound{}).Where("id = ?", ibID).Update("sub_sort_index", globalRank).Error; uErr != nil {
						return uErr
					}
				}
			} else if after, ok := strings.CutPrefix(k, "fwd:"); ok {
				fwdID, convErr := strconv.Atoi(after)
				if convErr == nil && fwdID > 0 {
					globalRank++
					if uErr := tx.Model(&model.Forward{}).Where("id = ?", fwdID).Update("sub_sort_index", encodeForwardGlobalSortRank(globalRank)).Error; uErr != nil {
						return uErr
					}
				}
			} else if extID, ok := extIDByKey[k]; ok && extID > 0 {
				if uErr := tx.Model(&model.ClientExternalLink{}).Where("id = ?", extID).Update("sort_index", extRank).Error; uErr != nil {
					return uErr
				}
				extRank++
			}
		}
		return nil
	})
}

type sortableSubCandidate struct {
	item       SubPreviewItem
	tier       int
	sortIndex  int
	subRank    int
	tieBreakID int
}

func orderSubPreviewCandidates(candidates []sortableSubCandidate, rawCustomOrder string) []SubPreviewItem {
	slices.SortStableFunc(candidates, func(a, b sortableSubCandidate) int {
		if a.tier != b.tier {
			return a.tier - b.tier
		}
		if a.sortIndex != b.sortIndex {
			return a.sortIndex - b.sortIndex
		}
		if a.subRank != b.subRank {
			return a.subRank - b.subRank
		}
		return a.tieBreakID - b.tieBreakID
	})

	customOrder := parseStoredSubItemOrder(rawCustomOrder)
	if len(customOrder) > 0 {
		ordered := make([]SubPreviewItem, 0, len(candidates))
		usedIdx := make([]bool, len(candidates))
		for _, k := range customOrder {
			for i := range candidates {
				if !usedIdx[i] && candidates[i].item.Key == k {
					ordered = append(ordered, candidates[i].item)
					usedIdx[i] = true
				}
			}
		}
		for i := range candidates {
			if !usedIdx[i] {
				ordered = append(ordered, candidates[i].item)
			}
		}
		return ordered
	}

	out := make([]SubPreviewItem, 0, len(candidates))
	for _, c := range candidates {
		out = append(out, c.item)
	}
	return out
}
