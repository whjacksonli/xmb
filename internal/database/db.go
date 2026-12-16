package database

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path"
	"strings"
	"sync/atomic"
	"time"

	"github.com/whjacksonli/xmb/v2/internal/config"
	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/util/crypto"
	"github.com/whjacksonli/xmb/v2/internal/util/random"
	"github.com/whjacksonli/xmb/v2/internal/xray"

	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

var (
	db          *gorm.DB
	localNodeID atomic.Int64
)

const (
	DialectSQLite   = "sqlite"
	DialectPostgres = "postgres"
)

func IsPostgres() bool {
	if db == nil {
		return config.GetDBKind() == "postgres"
	}
	return db.Name() == "postgres"
}

func Dialect() string {
	if db == nil {
		return ""
	}
	return db.Name()
}

func allModels() []any {
	return []any{
		&model.User{},
		&model.Inbound{},
		&model.OutboundTraffics{},
		&model.Setting{},
		&model.InboundClientIps{},
		&xray.ClientTraffic{},
		&model.HistoryOfSeeders{},
		&model.Node{},
		&model.ApiToken{},
		&model.ClientRecord{},
		&model.ClientInbound{},
		&model.ClientExternalLink{},
		&model.InboundFallback{},
		&model.NodeClientTraffic{},
		&model.NodeClientIp{},
		&model.ClientGlobalTraffic{},
		&model.XrayTrafficReceipt{},
		&model.NodeXraySetting{},
		&model.FirewallRule{},
		&model.Forward{},
	}
}

// EnsureFirstUser is called by the server, which can print the generated login
// once. CLI database initialization must not silently create a default account.
func EnsureFirstUser() (username, password string, err error) {
	empty, err := isTableEmpty("users")
	if err != nil || !empty {
		return "", "", err
	}
	username, password = random.Seq(10), random.Seq(16)
	hashedPassword, err := crypto.HashPasswordAsBcrypt(password)
	if err != nil {
		return "", "", err
	}
	if err := db.Create(&model.User{Username: username, Password: hashedPassword}).Error; err != nil {
		return "", "", err
	}
	return username, password, nil
}

func isTableEmpty(tableName string) (bool, error) {
	var count int64
	err := db.Table(tableName).Count(&count).Error
	return count == 0, err
}

func InitDB(dbPath string) error {
	var gormLogger logger.Interface
	if config.IsDebug() {
		gormLogger = logger.New(
			log.New(os.Stdout, "\r\n", log.LstdFlags),
			logger.Config{
				SlowThreshold:             time.Second,
				LogLevel:                  logger.Info,
				IgnoreRecordNotFoundError: true,
				Colorful:                  true,
			},
		)
	} else {
		gormLogger = logger.Discard
	}
	c := &gorm.Config{Logger: gormLogger, DisableForeignKeyConstraintWhenMigrating: true}

	var err error
	switch config.GetDBKind() {
	case "postgres":
		dsn := config.GetDBDSN()
		if dsn == "" {
			return errors.New("XMB_DB_TYPE=postgres (or XUI_DB_TYPE=postgres) but XMB_DB_DSN/XUI_DB_DSN is empty")
		}
		db, err = gorm.Open(postgres.Open(dsn), c)
		if err != nil {
			return err
		}
	default:
		dir := path.Dir(dbPath)
		if err = os.MkdirAll(dir, 0o700); err != nil {
			return err
		}

		sync := sqliteSynchronous()
		dsn := dbPath + "?_journal_mode=DELETE&_busy_timeout=10000&_synchronous=" + sync + "&_txlock=immediate"
		db, err = gorm.Open(sqlite.Open(dsn), c)
		if err != nil {
			return err
		}
		if err := restrictSQLiteFilePerms(dbPath); err != nil {
			log.Printf("restrict SQLite file permissions: %v", err)
		}
		sqlDB, err := db.DB()
		if err != nil {
			return err
		}

		pragmas := []string{
			"PRAGMA journal_mode=DELETE",
			"PRAGMA busy_timeout=10000",
			"PRAGMA synchronous=" + sync,
			fmt.Sprintf("PRAGMA cache_size=-%d", config.GetPositiveIntEnv("DB_CACHE_MB", 32)*1024),
			fmt.Sprintf("PRAGMA mmap_size=%d", int64(config.GetPositiveIntEnv("DB_MMAP_MB", 256))*1024*1024),
			"PRAGMA temp_store=MEMORY",
		}
		for _, p := range pragmas {
			if _, err := sqlDB.ExecContext(context.Background(), p); err != nil {
				return err
			}
		}
	}

	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	var maxOpen, maxIdle int
	switch config.GetDBKind() {
	case "postgres":
		maxOpen = config.GetPositiveIntEnv("DB_MAX_OPEN_CONNS", 25)
		maxIdle = config.GetPositiveIntEnv("DB_MAX_IDLE_CONNS", 25)
	default:
		maxOpen = config.GetPositiveIntEnv("DB_MAX_OPEN_CONNS", 8)
		maxIdle = config.GetPositiveIntEnv("DB_MAX_IDLE_CONNS", 4)
	}
	sqlDB.SetMaxOpenConns(maxOpen)
	sqlDB.SetMaxIdleConns(maxIdle)
	sqlDB.SetConnMaxLifetime(time.Hour)
	sqlDB.SetConnMaxIdleTime(30 * time.Minute)

	if err := initModels(); err != nil {
		return err
	}

	isUsersEmpty, err := isTableEmpty("users")
	if err != nil {
		return err
	}

	if err := runSeeders(isUsersEmpty); err != nil {
		return err
	}

	return ensureLocalMasterNode()
}

func ensureLocalMasterNode() error {
	if db == nil {
		return nil
	}
	var local model.Node
	err := db.Where("mode = ?", "local").Order("id asc").First(&local).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		name := "主控"
		var nameClash int64
		if db.Model(&model.Node{}).Where("name = ?", name).Count(&nameClash).Error == nil && nameClash > 0 {
			name = "主控 (本机)"
		}
		local = model.Node{
			Name:            name,
			Mode:            "local",
			Role:            "landing",
			Scheme:          "https",
			Port:            443,
			BasePath:        "/",
			Enable:          true,
			Status:          "online",
			InboundSyncMode: "all",
			InboundTags:     []string{},
			QuotaMode:       "both",
			QuotaResetDay:   1,
			QuotaAction:     "alert",
			FwSshPort:       22,
			FwSshEnabled:    true,
			FwAutoEnabled:   true,
			FwCustomEnabled: true,
		}
		if err := db.Create(&local).Error; err != nil {
			return err
		}
	} else if err != nil {
		return err
	} else if local.Role == "" {
		_ = db.Model(&model.Node{}).Where("id = ?", local.Id).Update("role", "landing").Error
	}

	localNodeID.Store(int64(local.Id))

	if err := db.Model(&model.Inbound{}).Where("node_id IS NULL").Update("node_id", local.Id).Error; err != nil {
		return err
	}
	return seedLocalNodeXraySettingFromTemplate(local.Id)
}

func seedLocalNodeXraySettingFromTemplate(nodeID int) error {
	if db == nil || nodeID <= 0 {
		return nil
	}
	var existingCount int64
	if err := db.Model(&model.NodeXraySetting{}).Where("node_id = ?", nodeID).Count(&existingCount).Error; err != nil || existingCount > 0 {
		return err
	}
	var tplRow model.Setting
	err := db.Where("key = ?", "xrayTemplateConfig").First(&tplRow).Error
	if errors.Is(err, gorm.ErrRecordNotFound) || strings.TrimSpace(tplRow.Value) == "" {
		return nil
	}
	if err != nil {
		return err
	}
	var parsed map[string]json.RawMessage
	if json.Unmarshal([]byte(tplRow.Value), &parsed) != nil || parsed == nil {
		return nil
	}
	outbounds := strings.TrimSpace(string(parsed["outbounds"]))
	routing := strings.TrimSpace(string(parsed["routing"]))
	dns := strings.TrimSpace(string(parsed["dns"]))
	if outbounds == "" && routing == "" {
		return nil
	}
	seed := model.NodeXraySetting{
		NodeID:    nodeID,
		Outbounds: outbounds,
		Routing:   routing,
		DNS:       dns,
	}
	return db.Create(&seed).Error
}

func LocalNodeID() int {
	if id := int(localNodeID.Load()); id > 0 {
		return id
	}
	if db == nil {
		return 0
	}
	var local model.Node
	if err := db.Select("id").Where("mode = ?", "local").Order("id asc").First(&local).Error; err == nil && local.Id > 0 {
		localNodeID.Store(int64(local.Id))
		return local.Id
	}
	return 0
}

func IsLocalNodeID(nodeID *int) bool {
	if nodeID == nil || *nodeID <= 0 {
		return true
	}
	lid := LocalNodeID()
	return lid > 0 && *nodeID == lid
}

func restrictSQLiteFilePerms(dbPath string) error {
	for _, name := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
		if err := os.Chmod(name, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func sqliteSynchronous() string {
	switch strings.ToUpper(config.GetenvTrimmed("DB_SYNCHRONOUS")) {
	case "OFF":
		return "OFF"
	case "NORMAL":
		return "NORMAL"
	case "EXTRA":
		return "EXTRA"
	default:
		return "FULL"
	}
}

func CloseDB() error {
	localNodeID.Store(0)
	if db != nil {
		sqlDB, err := db.DB()
		if err != nil {
			return err
		}
		return sqlDB.Close()
	}
	return nil
}

func GetDB() *gorm.DB {
	return db
}

func IsNotFound(err error) bool {
	return errors.Is(err, gorm.ErrRecordNotFound)
}

func IsSQLiteDB(file io.ReaderAt) (bool, error) {
	signature := []byte("SQLite format 3\x00")
	buf := make([]byte, len(signature))
	_, err := file.ReadAt(buf, 0)
	if err != nil {
		return false, err
	}
	return bytes.Equal(buf, signature), nil
}

func Checkpoint() error {
	if IsPostgres() {
		return nil
	}
	return db.Exec("PRAGMA wal_checkpoint;").Error
}

func ValidateSQLiteDB(dbPath string) error {
	if _, err := os.Stat(dbPath); err != nil {
		return err
	}
	gdb, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		return err
	}
	sqlDB, err := gdb.DB()
	if err != nil {
		return err
	}
	defer sqlDB.Close()
	var res string
	if err := gdb.Raw("PRAGMA integrity_check;").Scan(&res).Error; err != nil {
		return err
	}
	if res != "ok" {
		return errors.New("sqlite integrity check failed: " + res)
	}
	return nil
}

func ReadSQLiteInboundsAndSettings(dbPath string) ([]*model.Inbound, []model.Setting, error) {
	gdb, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		return nil, nil, err
	}
	sqlDB, err := gdb.DB()
	if err != nil {
		return nil, nil, err
	}
	defer sqlDB.Close()
	var inbounds []*model.Inbound
	if err := gdb.Order("id").Find(&inbounds).Error; err != nil {
		return nil, nil, err
	}
	var settings []model.Setting
	if err := gdb.Find(&settings).Error; err != nil {
		return nil, nil, err
	}
	return inbounds, settings, nil
}
