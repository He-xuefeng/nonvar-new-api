package migration_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

type migrationChannel struct {
	ID       int `gorm:"primaryKey"`
	Type     int
	BaseURL  string
	Settings *string `gorm:"type:text"`
}

func (migrationChannel) TableName() string { return "channels" }

type migrationOption struct {
	Key   string `gorm:"primaryKey;size:191"`
	Value string `gorm:"type:text"`
}

func (migrationOption) TableName() string { return "options" }

type migrationState struct {
	Channels []migrationChannel
	Options  []migrationOption
}

func imageMigrationDB(t *testing.T) *gorm.DB {
	t.Helper()
	config := &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)}
	name := fmt.Sprintf("codex_image_resolution_%d", time.Now().UnixNano())
	dsn := os.Getenv("IMAGE_SPEC_POSTGRES_TEST_DSN")
	if dsn == "" {
		t.Skip("IMAGE_SPEC_POSTGRES_TEST_DSN is required for real PostgreSQL verification")
	}
	parsed, err := pgx.ParseConfig(dsn)
	require.NoError(t, err)
	parsed.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	admin := stdlib.OpenDB(*parsed)
	_, err = admin.Exec(`CREATE SCHEMA "` + name + `"`)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, dropErr := admin.Exec(`DROP SCHEMA "` + name + `" CASCADE`)
		assert.NoError(t, dropErr)
		assert.NoError(t, admin.Close())
	})
	parsed.RuntimeParams["search_path"] = name
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: stdlib.OpenDB(*parsed)}), config)
	require.NoError(t, err)
	connection, err := db.DB()
	require.NoError(t, err)
	connection.SetMaxOpenConns(1)
	t.Cleanup(func() { assert.NoError(t, connection.Close()) })
	require.NoError(t, db.AutoMigrate(&migrationChannel{}, &migrationOption{}))
	var version string
	require.NoError(t, db.Raw("SELECT version()").Scan(&version).Error)
	t.Logf("real PostgreSQL: %s", version)
	return db
}

func runImageMigration(t *testing.T, db *gorm.DB, direction string, channelID int) error {
	t.Helper()
	script, err := os.ReadFile("image-resolution.postgresql." + direction + ".sql")
	require.NoError(t, err)
	source := strings.Replace(string(script), "VALUES (0); -- channel_id:", fmt.Sprintf("VALUES (%d); -- channel_id:", channelID), 1)
	connection, err := db.DB()
	require.NoError(t, err)
	ctx := context.Background()
	conn, err := connection.Conn(ctx)
	require.NoError(t, err)
	defer conn.Close()
	_, err = conn.ExecContext(ctx, source)
	if err != nil {
		_, _ = conn.ExecContext(ctx, "ROLLBACK")
		for _, table := range []string{"_image_resolution_plan", "_image_resolution_guard", "_image_resolution_input"} {
			_, cleanupErr := conn.ExecContext(ctx, "DROP TABLE IF EXISTS "+table)
			require.NoError(t, cleanupErr)
		}
	}
	return err
}

func readImageMigrationState(t *testing.T, db *gorm.DB) migrationState {
	t.Helper()
	var state migrationState
	require.NoError(t, db.Order("id").Find(&state.Channels).Error)
	require.NoError(t, db.Order(clause.OrderByColumn{Column: clause.Column{Name: "key"}}).Find(&state.Options).Error)
	return state
}

func TestImageResolutionMigration(t *testing.T) {
	const modeKey = "billing_setting.billing_mode"
	const exprKey = "billing_setting.billing_expr"
	models := []string{"gpt-image-2", "gpt-image-2.5", "gpt-image-2.5-flare", "gpt-image-2.5-sunburst", "gpt-image-2.6", "gpt-image-2.6-flare", "gpt-image-2.6-sunburst"}
	t.Run("postgresql", func(t *testing.T) {
		db := imageMigrationDB(t)
		for _, configured := range []bool{false, true} {
			t.Run(fmt.Sprintf("existing_configuration=%t", configured), func(t *testing.T) {
				require.NoError(t, db.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(&migrationChannel{}).Error)
				require.NoError(t, db.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(&migrationOption{}).Error)
				settings := ""
				if configured {
					settings = `{"image_size_mode":"native","unrelated":42,"image_size_model_modes":{"other-image":"native","gpt-image-2.5":"native"}}`
					require.NoError(t, db.Create(&[]migrationOption{
						{Key: modeKey, Value: `{"unrelated":"ratio", "gpt-image-2.5":"ratio"}`},
						{Key: exprKey, Value: `{"unrelated":"tier(\"base\", p * 1)", "gpt-image-2.5":"old"}`},
					}).Error)
				}
				otherSettings := `{"image_size_mode":"native"}`
				require.NoError(t, db.Create(&[]migrationChannel{
					{ID: 42, Type: 1, BaseURL: "https://claudeapis.xyz", Settings: &settings},
					{ID: 43, Type: 1, BaseURL: "https://other.invalid", Settings: &otherSettings},
					{ID: 44, Type: 1, BaseURL: "https://claudeapis.xyz", Settings: &otherSettings},
				}).Error)
				before := readImageMigrationState(t, db)
				for range 2 {
					require.NoError(t, runImageMigration(t, db, "up", 42))
				}
				applied := readImageMigrationState(t, db)
				assert.Equal(t, before.Channels[1], applied.Channels[1])
				assert.Equal(t, before.Channels[2], applied.Channels[2])
				for _, direction := range []string{"up", "down"} {
					require.Error(t, runImageMigration(t, db, direction, 44))
					assert.Equal(t, applied, readImageMigrationState(t, db))
				}
				var mapping dto.ChannelOtherSettings
				require.NoError(t, common.UnmarshalJsonStr(*applied.Channels[0].Settings, &mapping))
				for _, name := range models {
					assert.Equal(t, "pixels", mapping.ImageSizeModelModes[name])
				}
				if configured {
					assert.Equal(t, "native", mapping.ImageSizeMode)
					assert.Equal(t, "native", mapping.ImageSizeModelModes["other-image"])
				}
				for _, option := range applied.Options {
					var prices map[string]string
					require.NoError(t, common.UnmarshalJsonStr(option.Value, &prices))
					for _, name := range models {
						if option.Key == modeKey {
							assert.Equal(t, "tiered_expr", prices[name])
							continue
						}
						for _, tier := range []struct {
							resolution string
							cost       float64
						}{{"1K", 20000}, {"2K", 40000}, {"4K", 60000}} {
							body, err := common.Marshal(map[string]string{"resolution": tier.resolution})
							require.NoError(t, err)
							count := 2
							cost, _, err := billingexpr.RunExprWithRequest(prices[name], billingexpr.TokenParams{}, billingexpr.RequestInput{Body: body, ImageCount: &count})
							require.NoError(t, err)
							assert.Equal(t, tier.cost, cost)
						}
					}
					if configured {
						assert.Contains(t, prices, "unrelated")
					}
				}
				// Configuration drift must abort both reapply and rollback without overwriting it.
				drift := `{"new-admin-value":"keep"}`
				require.NoError(t, db.Model(&migrationOption{}).Where(map[string]any{"key": exprKey}).Update("value", drift).Error)
				changed := readImageMigrationState(t, db)
				for _, direction := range []string{"up", "down"} {
					require.Error(t, runImageMigration(t, db, direction, 42))
					assert.Equal(t, changed, readImageMigrationState(t, db))
				}
				for _, option := range applied.Options {
					require.NoError(t, db.Save(&option).Error)
				}
				for range 2 {
					require.NoError(t, runImageMigration(t, db, "down", 42))
				}
				assert.Equal(t, before, readImageMigrationState(t, db))
				for _, id := range []int{0, 43, 999} {
					require.Error(t, runImageMigration(t, db, "up", id))
					assert.Equal(t, before, readImageMigrationState(t, db))
				}
				for _, invalid := range []string{`{"image_size_model_modes":null}`, `{bad`, `[]`} {
					require.NoError(t, db.Model(&migrationChannel{}).Where("id = ?", 42).Update("settings", invalid).Error)
					invalidState := readImageMigrationState(t, db)
					require.Error(t, runImageMigration(t, db, "up", 42))
					assert.Equal(t, invalidState, readImageMigrationState(t, db))
				}
			})
		}
	})
}
