package config

import (
	"os"
	"regexp"
	"strconv"
	"strings"
)

const (
	envPrefixPrimary = "XMB_"
	envPrefixLegacy  = "XUI_"

	DefaultRepository = "whjacksonli/xmb"
)

var repositoryRegex = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

func LookupEnvWithKey(suffix string) (value string, key string, ok bool) {
	primaryKey := envPrefixPrimary + suffix
	if val, exists := os.LookupEnv(primaryKey); exists {
		return val, primaryKey, true
	}
	legacyKey := envPrefixLegacy + suffix
	if val, exists := os.LookupEnv(legacyKey); exists {
		return val, legacyKey, true
	}
	return "", "", false
}

func LookupEnv(suffix string) (string, bool) {
	val, _, ok := LookupEnvWithKey(suffix)
	return val, ok
}

func Getenv(suffix string) string {
	val, _, _ := LookupEnvWithKey(suffix)
	return val
}

func GetenvDefault(suffix, fallback string) string {
	if val := Getenv(suffix); val != "" {
		return val
	}
	return fallback
}

func GetenvTrimmed(suffix string) string {
	return strings.TrimSpace(Getenv(suffix))
}

func GetenvTrimmedDefault(suffix, fallback string) string {
	if val := GetenvTrimmed(suffix); val != "" {
		return val
	}
	return fallback
}

func GetPositiveIntEnv(suffix string, fallback int) int {
	val := GetenvTrimmed(suffix)
	if val == "" {
		return fallback
	}
	n, err := strconv.Atoi(val)
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}

func IsPprofEnabled() bool {
	return Getenv("PPROF") == "true"
}

func IsFail2banConfigured() bool {
	_, ok := LookupEnv("ENABLE_FAIL2BAN")
	return ok
}

func IsFail2banEnabled() bool {
	val, ok := LookupEnv("ENABLE_FAIL2BAN")
	return !ok || val == "true"
}

func GetCustomRepository() (string, bool) {
	repo := GetenvTrimmed("REPO")
	if repositoryRegex.MatchString(repo) && repo != DefaultRepository {
		return repo, true
	}
	return "", false
}

func GetRepository() string {
	if repo, ok := GetCustomRepository(); ok {
		return repo
	}
	return DefaultRepository
}
