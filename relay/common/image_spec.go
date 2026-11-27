package common

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	hostcommon "github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/setting/model_setting"
	"github.com/gin-gonic/gin"
)

// ImageSpecification is the validated gateway specification. It is rebuilt
// for each channel attempt; the client DTO and multipart form stay unchanged.
type ImageSpecification struct {
	Mode        string
	AspectRatio string
	Resolution  string
	Size        string
	Fields      map[string]json.RawMessage
}

var imageSizePresets = map[string]map[string]string{
	"1K": {"1:1": "1024x1024", "2:3": "1024x1536", "3:2": "1536x1024", "4:3": "1024x768", "3:4": "768x1024", "16:9": "1536x864", "9:16": "864x1536", "21:9": "2016x864", "9:21": "864x2016"},
	"2K": {"1:1": "2048x2048", "2:3": "1360x2048", "3:2": "2048x1360", "4:3": "2048x1536", "3:4": "1536x2048", "16:9": "2048x1152", "9:16": "1152x2048", "21:9": "2688x1152", "9:21": "1152x2688"},
	"4K": {"1:1": "2880x2880", "2:3": "2336x3520", "3:2": "3520x2336", "4:3": "3312x2480", "3:4": "2480x3312", "16:9": "3840x2160", "9:16": "2160x3840", "21:9": "3840x1648", "9:21": "1648x3840"},
}

// ResolveImageSpecification reads only scalar fields, including multipart
// edits. Pixel limits belong to the opt-in preset profile, never native APIs.
func ResolveImageSpecification(c *gin.Context, request *dto.ImageRequest, info *RelayInfo) (ImageSpecification, error) {
	var settings dto.ChannelSettings
	var otherSettings dto.ChannelOtherSettings
	model := request.Model
	if info != nil && info.ChannelMeta != nil {
		settings = info.ChannelSetting
		otherSettings = info.ChannelOtherSettings
		if info.OriginModelName != "" {
			model = info.OriginModelName
		}
	} else if c != nil {
		settings, _ = hostcommon.GetContextKeyType[dto.ChannelSettings](c, constant.ContextKeyChannelSetting)
		otherSettings, _ = hostcommon.GetContextKeyType[dto.ChannelOtherSettings](c, constant.ContextKeyChannelOtherSetting)
	}
	mode := otherSettings.ImageSizeMode
	if override, ok := otherSettings.ImageSizeModelModes[model]; ok {
		mode = override
	}
	spec := ImageSpecification{Mode: mode, Size: request.Size}
	switch mode {
	case "":
		return spec, nil
	case "native", "pixels":
	default:
		return spec, fmt.Errorf("invalid image_size_mode: %s", mode)
	}
	if mode == "pixels" && (settings.PassThroughBodyEnabled || model_setting.GetGlobalSettings().PassThroughRequestEnabled) {
		return spec, fmt.Errorf("pixel image size mapping cannot be combined with request body passthrough")
	}
	values := make(map[string]string, 2)
	for _, name := range []string{"aspect_ratio", "resolution"} {
		var value string
		present := false
		if c != nil && c.Request != nil && c.Request.MultipartForm != nil {
			if fields, ok := c.Request.MultipartForm.Value[name]; ok {
				if len(fields) != 1 {
					return spec, fmt.Errorf("%s must occur exactly once", name)
				}
				value, present = fields[0], true
			}
		} else if raw, ok := request.Extra[name]; ok {
			present = true
			if err := hostcommon.Unmarshal(raw, &value); err != nil {
				return spec, fmt.Errorf("%s must be a string", name)
			}
		}
		if present {
			value = strings.TrimSpace(value)
			if value == "" || len(value) > 128 {
				return spec, fmt.Errorf("%s must be a non-empty string of at most 128 bytes", name)
			}
			values[name] = value
		}
	}
	if c != nil && c.Request != nil && c.Request.MultipartForm != nil && len(c.Request.MultipartForm.Value["size"]) > 1 {
		return spec, fmt.Errorf("size must occur at most once")
	}
	ratio, hasRatio := values["aspect_ratio"]
	resolution, hasResolution := values["resolution"]
	if hasResolution {
		resolution = strings.ToUpper(resolution)
		if _, ok := imageSizePresets[resolution]; !ok {
			return spec, fmt.Errorf("resolution must be 1K, 2K, or 4K")
		}
	}
	size := strings.TrimSpace(request.Size)
	// size="16:9" is also a ratio alias. Native channels keep the original
	// size field; pixel channels convert it only on their outbound copy.
	ratioAlias := strings.Contains(size, ":")
	if ratioAlias {
		if hasRatio && ratio != size {
			return spec, fmt.Errorf("size and aspect_ratio specify conflicting ratios")
		}
		ratio, hasRatio, size = size, true, ""
	}
	if size != "" && (hasRatio || hasResolution) {
		return spec, fmt.Errorf("size cannot be combined with aspect_ratio or resolution")
	}
	if mode == "native" {
		if !hasRatio && !hasResolution {
			// Classification is independent of the wire mode. This keeps a
			// native-to-pixels retry on the same frozen price for old size calls.
			for tier, presets := range imageSizePresets {
				for aspect, pixels := range presets {
					if strings.ToLower(size) == pixels {
						spec.AspectRatio, spec.Resolution = aspect, tier
						return spec, nil
					}
				}
			}
		}
		if hasRatio && ratio != "auto" {
			width, height, ok := strings.Cut(ratio, ":")
			w, wErr := strconv.ParseFloat(width, 64)
			h, hErr := strconv.ParseFloat(height, 64)
			if !ok || wErr != nil || hErr != nil || w <= 0 || h <= 0 || math.IsInf(w, 0) || math.IsInf(h, 0) || math.IsNaN(w) || math.IsNaN(h) {
				return spec, fmt.Errorf("aspect_ratio must be a positive width:height ratio or auto")
			}
		}
		spec.AspectRatio, spec.Resolution = ratio, resolution
		if hasRatio || hasResolution {
			spec.Fields = make(map[string]json.RawMessage, len(values))
			for name, value := range values {
				encoded, err := hostcommon.Marshal(value)
				if err != nil {
					return spec, err
				}
				spec.Fields[name] = encoded
			}
		}
		return spec, nil
	}
	if size != "" {
		size = strings.ToLower(size)
		for tier, presets := range imageSizePresets {
			for aspect, pixels := range presets {
				if size == pixels {
					spec.Size, spec.Resolution, spec.AspectRatio = pixels, tier, aspect
					return spec, nil
				}
			}
		}
		return spec, fmt.Errorf("size must match a supported 1K, 2K, or 4K image preset")
	}
	if !hasRatio {
		ratio = "1:1"
	}
	if !hasResolution {
		resolution = "1K"
	}
	pixels, ok := imageSizePresets[resolution][ratio]
	if !ok {
		return spec, fmt.Errorf("aspect_ratio is not supported by the pixel image size profile")
	}
	spec.AspectRatio, spec.Resolution, spec.Size = ratio, resolution, pixels
	return spec, nil
}

// ValidateImageSpecificationJSON checks the effective body after outbound
// plugins and channel overrides, before any request is sent to the provider.
func ValidateImageSpecificationJSON(spec ImageSpecification, body []byte) error {
	if spec.Mode == "" {
		return nil
	}
	var fields map[string]json.RawMessage
	if err := hostcommon.Unmarshal(body, &fields); err != nil {
		return err
	}
	var size string
	if raw, ok := fields["size"]; ok {
		if err := hostcommon.Unmarshal(raw, &size); err != nil {
			return fmt.Errorf("outbound image size must be a string")
		}
	}
	if size != spec.Size {
		return fmt.Errorf("outbound image size conflicts with the validated image specification")
	}
	for _, name := range []string{"aspect_ratio", "resolution"} {
		actual, present := fields[name]
		wanted, expected := spec.Fields[name]
		if present != expected {
			return fmt.Errorf("outbound %s conflicts with the validated image specification", name)
		}
		if !present {
			continue
		}
		var actualValue, expectedValue string
		if err := hostcommon.Unmarshal(actual, &actualValue); err != nil {
			return fmt.Errorf("outbound %s must be a string", name)
		}
		if err := hostcommon.Unmarshal(wanted, &expectedValue); err != nil {
			return err
		}
		if actualValue != expectedValue {
			return fmt.Errorf("outbound %s conflicts with the validated image specification", name)
		}
	}
	return nil
}
