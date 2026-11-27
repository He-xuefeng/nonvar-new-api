package relay

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/relay/channel/openai"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/model_setting"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

func imageSpecificationContext(t *testing.T, mode string, fields map[string]any, form bool) *gin.Context {
	t.Helper()
	var settings dto.ChannelOtherSettings
	settingsJSON, err := common.Marshal(map[string]any{"image_size_mode": mode})
	require.NoError(t, err)
	require.NoError(t, common.Unmarshal(settingsJSON, &settings))
	var body bytes.Buffer
	contentType := "application/json"
	path := "/v1/images/generations"
	if form {
		path = "/v1/images/edits"
		writer := multipart.NewWriter(&body)
		for key, value := range fields {
			if repeated, ok := value.([]string); ok {
				for _, item := range repeated {
					require.NoError(t, writer.WriteField(key, item))
				}
			} else {
				require.NoError(t, writer.WriteField(key, fmt.Sprint(value)))
			}
		}
		part, err := writer.CreateFormFile("image", "reference.png")
		require.NoError(t, err)
		_, err = part.Write([]byte("reference-image-bytes"))
		require.NoError(t, err)
		require.NoError(t, writer.Close())
		contentType = writer.FormDataContentType()
	} else {
		encoded, err := common.Marshal(fields)
		require.NoError(t, err)
		body.Write(encoded)
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, path, &body)
	c.Request.Header.Set("Content-Type", contentType)
	t.Cleanup(func() {
		common.CleanupBodyStorage(c)
		if c.Request.MultipartForm != nil {
			_ = c.Request.MultipartForm.RemoveAll()
		}
	})
	common.SetContextKey(c, constant.ContextKeyChannelSetting, dto.ChannelSettings{})
	common.SetContextKey(c, constant.ContextKeyChannelOtherSetting, settings)
	common.SetContextKey(c, constant.ContextKeyChannelType, constant.ChannelTypeOpenAI)
	common.SetContextKey(c, constant.ContextKeyOriginalModel, fmt.Sprint(fields["model"]))
	return c
}

func imageSpecificationRequest(t *testing.T, mode string, fields map[string]any, form bool) (*gin.Context, *dto.ImageRequest, *relaycommon.RelayInfo) {
	t.Helper()
	c := imageSpecificationContext(t, mode, fields, form)
	settings, ok := common.GetContextKeyType[dto.ChannelSettings](c, constant.ContextKeyChannelSetting)
	require.True(t, ok)
	otherSettings, ok := common.GetContextKeyType[dto.ChannelOtherSettings](c, constant.ContextKeyChannelOtherSetting)
	require.True(t, ok)
	request, err := helper.GetAndValidOpenAIImageRequest(c, relayconstant.Path2RelayMode(c.Request.URL.Path))
	require.NoError(t, err)
	info := &relaycommon.RelayInfo{
		Request: request, OriginModelName: request.Model,
		RelayMode:   relayconstant.Path2RelayMode(c.Request.URL.Path),
		ChannelMeta: &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeOpenAI, ChannelSetting: settings, ChannelOtherSettings: otherSettings},
	}
	return c, request, info
}

func imageSpecificationWire(t *testing.T, c *gin.Context, request *dto.ImageRequest, info *relaycommon.RelayInfo) (map[string]json.RawMessage, []byte) {
	t.Helper()
	adaptor := &openai.Adaptor{}
	adaptor.Init(info)
	converted, err := adaptor.ConvertImageRequest(c, info, *request)
	require.NoError(t, err)
	fields := make(map[string]json.RawMessage)
	if form, ok := converted.(*bytes.Buffer); ok {
		upstream := httptest.NewRequest(http.MethodPost, "/v1/images/edits", bytes.NewReader(form.Bytes()))
		upstream.Header.Set("Content-Type", c.Request.Header.Get("Content-Type"))
		require.NoError(t, upstream.ParseMultipartForm(1<<20))
		defer upstream.MultipartForm.RemoveAll()
		for name, values := range upstream.MultipartForm.Value {
			require.Len(t, values, 1, "duplicate field %s", name)
			fields[name], err = common.Marshal(values[0])
			require.NoError(t, err)
		}
		file, _, err := upstream.FormFile("image")
		require.NoError(t, err)
		defer file.Close()
		image, err := io.ReadAll(file)
		require.NoError(t, err)
		return fields, image
	}
	encoded, err := common.Marshal(converted)
	require.NoError(t, err)
	require.NoError(t, common.Unmarshal(encoded, &fields))
	return fields, nil
}

func TestImageSpecificationPixelsUseTheSameJSONAndMultipartSize(t *testing.T) {
	for _, form := range []bool{false, true} {
		t.Run(fmt.Sprintf("multipart=%t", form), func(t *testing.T) {
			c, request, info := imageSpecificationRequest(t, "pixels", map[string]any{
				"model": "gpt-image-2.6-sunburst", "prompt": "whale", "n": 1,
				"aspect_ratio": "16:9", "resolution": "4K", "output_format": "png",
			}, form)
			original, err := common.DeepCopy(request)
			require.NoError(t, err)
			fields, image := imageSpecificationWire(t, c, request, info)
			assert.Equal(t, `"3840x2160"`, string(fields["size"]))
			assert.NotContains(t, fields, "aspect_ratio")
			assert.NotContains(t, fields, "resolution")
			assert.Equal(t, original, request, "adapting one channel must not mutate the retry input")
			if form {
				assert.Equal(t, []byte("reference-image-bytes"), image)
				assert.Equal(t, "16:9", c.Request.MultipartForm.Value["aspect_ratio"][0])
			}
		})
	}
}

func TestImageSpecificationPresetDimensions(t *testing.T) {
	for _, preset := range []struct {
		ratio string
		sizes [3]string
	}{
		{"1:1", [3]string{"1024x1024", "2048x2048", "2880x2880"}},
		{"2:3", [3]string{"1024x1536", "1360x2048", "2336x3520"}},
		{"3:2", [3]string{"1536x1024", "2048x1360", "3520x2336"}},
		{"4:3", [3]string{"1024x768", "2048x1536", "3312x2480"}},
		{"3:4", [3]string{"768x1024", "1536x2048", "2480x3312"}},
		{"16:9", [3]string{"1536x864", "2048x1152", "3840x2160"}},
		{"9:16", [3]string{"864x1536", "1152x2048", "2160x3840"}},
		{"21:9", [3]string{"2016x864", "2688x1152", "3840x1648"}},
		{"9:21", [3]string{"864x2016", "1152x2688", "1648x3840"}},
	} {
		for index, tier := range []string{"1K", "2K", "4K"} {
			t.Run(preset.ratio+"/"+tier, func(t *testing.T) {
				c, request, info := imageSpecificationRequest(t, "pixels", map[string]any{
					"model": "gpt-image-2.6-sunburst", "prompt": "whale", "aspect_ratio": preset.ratio, "resolution": tier,
				}, false)
				fields, _ := imageSpecificationWire(t, c, request, info)
				assert.Equal(t, strconv.Quote(preset.sizes[index]), string(fields["size"]))
			})
		}
	}
}

func TestImageSpecificationSettingsPersistAcrossDatabases(t *testing.T) {
	for _, engine := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			var dialector gorm.Dialector
			versionSQL := "SELECT version()"
			switch engine {
			case "sqlite":
				dialector = sqlite.Open(":memory:")
				versionSQL = "SELECT sqlite_version()"
			case "mysql":
				dsn := os.Getenv("IMAGE_SPEC_MYSQL_TEST_DSN")
				if dsn == "" {
					t.Skip("IMAGE_SPEC_MYSQL_TEST_DSN is not configured")
				}
				dialector = mysql.Open(dsn)
			case "postgres":
				dsn := os.Getenv("IMAGE_SPEC_POSTGRES_TEST_DSN")
				if dsn == "" {
					t.Skip("IMAGE_SPEC_POSTGRES_TEST_DSN is not configured")
				}
				dialector = postgres.Open(dsn)
			}
			db, err := gorm.Open(dialector, &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			t.Cleanup(func() { _ = sqlDB.Close() })
			var version string
			require.NoError(t, db.Raw(versionSQL).Scan(&version).Error)
			t.Logf("real %s database: %s", engine, version)
			table := "codex_image_spec_" + common.GetRandomString(12)
			probe := db.Table(table).Session(&gorm.Session{})
			require.NoError(t, probe.AutoMigrate(&model.Channel{}))
			t.Cleanup(func() { assert.NoError(t, db.Migrator().DropTable(table)) })
			channel := model.Channel{Type: constant.ChannelTypeOpenAI, Key: "test-key", Name: "image-spec-settings"}
			channel.SetOtherSettings(dto.ChannelOtherSettings{AllowSafetyIdentifier: true})
			require.NoError(t, probe.Create(&channel).Error)
			var restored model.Channel
			require.NoError(t, probe.First(&restored, channel.Id).Error)
			legacy := restored.GetOtherSettings()
			assert.Empty(t, legacy.ImageSizeMode)
			assert.True(t, legacy.AllowSafetyIdentifier)
			legacy.ImageSizeMode = "pixels"
			legacy.ImageSizeModelModes = map[string]string{"native-model": "native", "old-model": ""}
			restored.SetOtherSettings(legacy)
			require.NoError(t, probe.Where("id = ?", restored.Id).Update("settings", restored.OtherSettings).Error)
			for range 2 {
				require.NoError(t, probe.AutoMigrate(&model.Channel{}))
			}
			var updated model.Channel
			require.NoError(t, probe.First(&updated, channel.Id).Error)
			assert.Equal(t, legacy, updated.GetOtherSettings(), "old flags and model-specific modes must survive persistence and migration")
		})
	}
}

func TestImageSpecificationNativePreservesOnlyDeclaredExtensionFields(t *testing.T) {
	for _, form := range []bool{false, true} {
		t.Run(fmt.Sprintf("multipart=%t", form), func(t *testing.T) {
			c, request, info := imageSpecificationRequest(t, "native", map[string]any{
				"model": "native-image", "prompt": "whale", "aspect_ratio": "4:1", "resolution": "4K",
				"unknown_json_extension": "must-not-be-restored",
			}, form)
			fields, _ := imageSpecificationWire(t, c, request, info)
			assert.Equal(t, `"4:1"`, string(fields["aspect_ratio"]))
			assert.Equal(t, `"4K"`, string(fields["resolution"]))
			assert.NotContains(t, fields, "size", "native ratios must not use the pixel profile")
			if !form {
				assert.NotContains(t, fields, "unknown_json_extension")
			}
		})
	}
}

func TestImageSpecificationBillingUsesValidatedResolution(t *testing.T) {
	for _, tc := range []struct {
		resolution, size string
		cost             float64
	}{
		{"1K", "1536x864", 10000},
		{"2K", "2048x1152", 20000},
		{"4K", "3840x2160", 30000},
	} {
		for _, form := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/multipart=%t", tc.resolution, form), func(t *testing.T) {
				c, request, info := imageSpecificationRequest(t, "pixels", map[string]any{
					"model": "gpt-image-2.6-sunburst", "prompt": "private prompt", "n": 1,
					"aspect_ratio": "16:9", "resolution": tc.resolution,
				}, form)
				input, err := helper.ResolveImageBillingRequestInput(c, info, billingexpr.RequestInput{})
				require.NoError(t, err)
				var fields map[string]json.RawMessage
				require.NoError(t, common.Unmarshal(input.Body, &fields))
				assert.Equal(t, strconv.Quote(tc.resolution), string(fields["resolution"]))
				assert.Equal(t, strconv.Quote(tc.size), string(fields["size"]))
				assert.NotContains(t, fields, "prompt")
				assert.NotContains(t, string(input.Body), "reference-image-bytes")
				expression := `(param("resolution") == "4K" ? tier("4K", fixed(0.03)) : param("resolution") == "2K" ? tier("2K", fixed(0.02)) : tier("1K", fixed(0.01))) * image_count`
				cost, trace, err := billingexpr.RunExprWithRequest(expression, billingexpr.TokenParams{}, input)
				require.NoError(t, err)
				assert.Equal(t, tc.cost, cost)
				assert.Equal(t, tc.resolution, trace.MatchedTier)
				count := 3
				input.ImageCount = &count
				cost, _, err = billingexpr.RunExprWithRequest(expression, billingexpr.TokenParams{}, input)
				require.NoError(t, err)
				assert.Equal(t, tc.cost*3, cost, "quantity is applied once")
				original := request.Size
				imageSpecificationWire(t, c, request, info)
				assert.Equal(t, original, request.Size)
			})
		}
	}
}

func TestImageSpecificationRejectsInvalidInputDuringRequestValidation(t *testing.T) {
	for _, tc := range []struct {
		name, mode string
		fields     map[string]any
		form       bool
	}{
		{"non-string resolution", "pixels", map[string]any{"resolution": true}, false},
		{"non-string ratio", "pixels", map[string]any{"aspect_ratio": 16}, false},
		{"unknown tier", "pixels", map[string]any{"resolution": "8K"}, false},
		{"unsupported preset ratio", "pixels", map[string]any{"aspect_ratio": "4:1"}, false},
		{"custom pixels", "pixels", map[string]any{"size": "1600x1008"}, false},
		{"conflicting pixel size", "pixels", map[string]any{"size": "3840x2160", "resolution": "1K"}, false},
		{"zero native ratio", "native", map[string]any{"aspect_ratio": "0:1"}, false},
		{"overflow native ratio", "native", map[string]any{"aspect_ratio": "1e999:1"}, false},
		{"negative native ratio", "native", map[string]any{"aspect_ratio": "-1:1"}, true},
		{"duplicate resolution", "pixels", map[string]any{"resolution": []string{"1K", "4K"}}, true},
		{"duplicate pixel size", "pixels", map[string]any{"size": []string{"1024x1024", "3840x2160"}}, true},
		{"unknown mode", "unknown", map[string]any{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fields := map[string]any{"model": "gpt-image-2.6-sunburst", "prompt": "whale"}
			for key, value := range tc.fields {
				fields[key] = value
			}
			c := imageSpecificationContext(t, tc.mode, fields, tc.form)
			_, err := helper.GetAndValidOpenAIImageRequest(c, relayconstant.Path2RelayMode(c.Request.URL.Path))
			require.Error(t, err)
		})
	}
}

func TestImageSpecificationLegacyRequestsAndPixelSizesRemainCompatible(t *testing.T) {
	for _, tc := range []struct {
		name, mode, size, resolution string
		fields                       map[string]any
	}{
		{"legacy JSON keeps its size and ignores old unknown fields", "", "4096x4096", "", map[string]any{"aspect_ratio": false, "resolution": "custom"}},
		{"native pixels are not limited to the GPT preset profile", "native", "4096x4096", "", nil},
		{"known 2K ultrawide does not use the longest edge as its tier", "pixels", "2688x1152", "2K", nil},
		{"known 4K square", "pixels", "2880x2880", "4K", nil},
		{"native known 4K size keeps its tier", "native", "3840x2160", "4K", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fields := map[string]any{"model": "gpt-image-2.6-sunburst", "prompt": "whale", "size": tc.size}
			for key, value := range tc.fields {
				fields[key] = value
			}
			c, request, info := imageSpecificationRequest(t, tc.mode, fields, false)
			wire, _ := imageSpecificationWire(t, c, request, info)
			assert.Equal(t, strconv.Quote(tc.size), string(wire["size"]))
			assert.NotContains(t, wire, "aspect_ratio")
			input, err := helper.ResolveImageBillingRequestInput(c, info, billingexpr.RequestInput{})
			require.NoError(t, err)
			var scalar map[string]json.RawMessage
			require.NoError(t, common.Unmarshal(input.Body, &scalar))
			if tc.resolution == "" {
				assert.NotContains(t, scalar, "resolution")
			} else {
				assert.Equal(t, strconv.Quote(tc.resolution), string(scalar["resolution"]))
			}
		})
	}
}

func TestImageSpecificationChannelRetriesDoNotChangeClientInput(t *testing.T) {
	for _, form := range []bool{false, true} {
		t.Run(fmt.Sprintf("multipart=%t", form), func(t *testing.T) {
			c, request, info := imageSpecificationRequest(t, "pixels", map[string]any{
				"model": "gpt-image-2.6-sunburst", "prompt": "whale", "aspect_ratio": "9:16", "resolution": "4K",
			}, form)
			frozen, err := helper.ResolveImageBillingRequestInput(c, info, billingexpr.RequestInput{})
			require.NoError(t, err)
			frozenBody := bytes.Clone(frozen.Body)
			info.BillingRequestInput = &frozen
			for _, mode := range []string{"pixels", "native", "pixels"} {
				info.ChannelOtherSettings.ImageSizeMode = mode
				wire, _ := imageSpecificationWire(t, c, request, info)
				if mode == "pixels" {
					assert.Equal(t, `"2160x3840"`, string(wire["size"]))
					assert.NotContains(t, wire, "aspect_ratio")
				} else {
					assert.Equal(t, `"9:16"`, string(wire["aspect_ratio"]))
					assert.Equal(t, `"4K"`, string(wire["resolution"]))
					assert.NotContains(t, wire, "size")
				}
				assert.Equal(t, "", request.Size)
				assert.Equal(t, frozenBody, info.BillingRequestInput.Body)
			}
		})
	}
}

func TestImageSpecificationNativePixelSizeKeepsItsPriceOnRetry(t *testing.T) {
	for _, form := range []bool{false, true} {
		t.Run(fmt.Sprintf("multipart=%t", form), func(t *testing.T) {
			c, request, info := imageSpecificationRequest(t, "native", map[string]any{
				"model": "gpt-image-2.6-sunburst", "prompt": "whale", "size": "3840x2160",
			}, form)
			input, err := helper.ResolveImageBillingRequestInput(c, info, billingexpr.RequestInput{})
			require.NoError(t, err)
			expression := `(param("resolution") == "4K" ? tier("4K", fixed(0.03)) : tier("1K", fixed(0.01))) * image_count`
			cost, _, err := billingexpr.RunExprWithRequest(expression, billingexpr.TokenParams{}, input)
			require.NoError(t, err)
			assert.Equal(t, float64(30000), cost)
			info.BillingRequestInput = &input
			info.ChannelOtherSettings.ImageSizeMode = "pixels"
			fields, _ := imageSpecificationWire(t, c, request, info)
			assert.Equal(t, `"3840x2160"`, string(fields["size"]))
			cost, _, err = billingexpr.RunExprWithRequest(expression, billingexpr.TokenParams{}, *info.BillingRequestInput)
			require.NoError(t, err)
			assert.Equal(t, float64(30000), cost)
		})
	}
}

func TestImageSpecificationSupportsRatioSizeAliasAndModelModeOverrides(t *testing.T) {
	for _, mode := range []string{"pixels", "native"} {
		c := imageSpecificationContext(t, "pixels", map[string]any{
			"model": "image-alias", "prompt": "whale", "size": "9:16", "resolution": "4K",
		}, false)
		settings := dto.ChannelOtherSettings{ImageSizeMode: "pixels", ImageSizeModelModes: map[string]string{"image-alias": mode}}
		common.SetContextKey(c, constant.ContextKeyChannelOtherSetting, settings)
		request, err := helper.GetAndValidOpenAIImageRequest(c, relayconstant.RelayModeImagesGenerations)
		require.NoError(t, err)
		info := &relaycommon.RelayInfo{
			Request: request, OriginModelName: "image-alias",
			ChannelMeta: &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeOpenAI, ChannelOtherSettings: settings},
		}
		request.Model = "mapped-upstream-model"
		fields, _ := imageSpecificationWire(t, c, request, info)
		if mode == "pixels" {
			assert.Equal(t, `"2160x3840"`, string(fields["size"]))
			assert.NotContains(t, fields, "resolution")
		} else {
			assert.Equal(t, `"9:16"`, string(fields["size"]))
			assert.Equal(t, `"4K"`, string(fields["resolution"]))
		}
	}
}

func TestImageSpecificationMultipartRetryPreservesOriginalContentType(t *testing.T) {
	service.InitHttpClient()
	type received struct {
		size, ratio, resolution, image, err string
	}
	requests := make(chan received, 2)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		result := received{}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			result.err = err.Error()
		} else {
			defer r.MultipartForm.RemoveAll()
			result.size, result.ratio, result.resolution = r.FormValue("size"), r.FormValue("aspect_ratio"), r.FormValue("resolution")
			file, _, err := r.FormFile("image")
			if err != nil {
				result.err = err.Error()
			} else {
				data, err := io.ReadAll(file)
				_ = file.Close()
				result.image = string(data)
				if err != nil {
					result.err = err.Error()
				}
			}
		}
		requests <- result
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"type":"test_stop","message":"stop after request capture"}}`)
	}))
	defer upstream.Close()
	c, _, info := imageSpecificationRequest(t, "pixels", map[string]any{
		"model": "gpt-image-2.6-sunburst", "prompt": "whale", "aspect_ratio": "16:9", "resolution": "4K",
	}, true)
	info.RequestHeaders = map[string]string{"Content-Type": c.Request.Header.Get("Content-Type")}
	common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, upstream.URL)
	apiErr := ImageHelper(c, info)
	require.NotNil(t, apiErr)
	first := <-requests
	assert.Empty(t, first.err)
	assert.Equal(t, "3840x2160", first.size)
	assert.Equal(t, "reference-image-bytes", first.image)
	settings := dto.ChannelSettings{PassThroughBodyEnabled: true}
	common.SetContextKey(c, constant.ContextKeyChannelSetting, settings)
	common.SetContextKey(c, constant.ContextKeyChannelOtherSetting, dto.ChannelOtherSettings{ImageSizeMode: "native"})
	storage, err := common.GetBodyStorage(c)
	require.NoError(t, err)
	c.Request.Body, err = storage.NewReader()
	require.NoError(t, err)
	apiErr = ImageHelper(c, info)
	require.NotNil(t, apiErr)
	second := <-requests
	assert.Empty(t, second.err)
	assert.Empty(t, second.size)
	assert.Equal(t, "16:9", second.ratio)
	assert.Equal(t, "4K", second.resolution)
	assert.Equal(t, "reference-image-bytes", second.image)
}

func TestImageSpecificationRejectsPassthroughConflicts(t *testing.T) {
	global := model_setting.GetGlobalSettings()
	previous := global.PassThroughRequestEnabled
	t.Cleanup(func() { global.PassThroughRequestEnabled = previous })
	for _, channelPass := range []bool{false, true} {
		t.Run(fmt.Sprintf("channel_passthrough=%t", channelPass), func(t *testing.T) {
			c := imageSpecificationContext(t, "pixels", map[string]any{"model": "gpt-image-2.6-sunburst", "prompt": "whale"}, false)
			settings, ok := common.GetContextKeyType[dto.ChannelSettings](c, constant.ContextKeyChannelSetting)
			require.True(t, ok)
			settings.PassThroughBodyEnabled = channelPass
			common.SetContextKey(c, constant.ContextKeyChannelSetting, settings)
			global.PassThroughRequestEnabled = !channelPass
			_, err := helper.GetAndValidOpenAIImageRequest(c, relayconstant.RelayModeImagesGenerations)
			require.ErrorContains(t, err, "passthrough")
		})
	}
}

func TestImageSpecificationOutboundGeometryCannotChangeAfterPricing(t *testing.T) {
	for _, replacement := range []map[string]any{{"size": "3840x2160"}, {"resolution": "4K"}, {"aspect_ratio": "1:1"}} {
		t.Run(fmt.Sprint(replacement), func(t *testing.T) {
			called := false
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true }))
			defer upstream.Close()
			c, _, info := imageSpecificationRequest(t, "pixels", map[string]any{
				"model": "gpt-image-2.6-sunburst", "prompt": "whale", "aspect_ratio": "16:9", "resolution": "1K",
			}, false)
			common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, upstream.URL)
			common.SetContextKey(c, constant.ContextKeyChannelParamOverride, replacement)
			apiErr := ImageHelper(c, info)
			require.NotNil(t, apiErr)
			assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)
			assert.Contains(t, apiErr.Error(), "conflicts with the validated image specification")
			assert.False(t, called, "reject before sending a differently priced image request")
		})
	}
}

func TestImageSpecificationRetryCannotDiscardTheFrozenResolution(t *testing.T) {
	c, _, info := imageSpecificationRequest(t, "pixels", map[string]any{
		"model": "gpt-image-2.6-sunburst", "prompt": "whale",
	}, false)
	frozen, err := helper.ResolveImageBillingRequestInput(c, info, billingexpr.RequestInput{})
	require.NoError(t, err)
	count := 1
	info.BillingRequestInput = &frozen
	info.TieredBillingSnapshot = &billingexpr.BillingSnapshot{EstimatedImageCount: &count}
	common.SetContextKey(c, constant.ContextKeyChannelOtherSetting, dto.ChannelOtherSettings{ImageSizeMode: "native"})
	apiErr := ImageHelper(c, info)
	require.NotNil(t, apiErr)
	assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)
	assert.Contains(t, apiErr.Error(), "frozen image resolution")
}
