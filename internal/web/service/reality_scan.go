package service

import "github.com/whjacksonli/xmb/v2/internal/realityscan"

func (s *ServerService) ScanRealityTarget(target string) (*realityscan.RealityScanResult, error) {
	return realityscan.ScanTarget(target)
}

func (s *ServerService) ScanRealityTargets(targetsCSV string) ([]*realityscan.RealityScanResult, error) {
	return realityscan.ScanTargets(targetsCSV)
}
