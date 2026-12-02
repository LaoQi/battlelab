package agent

import (
	"math"
	"strings"

	"github.com/LaoQi/battlelab/tools/types"
)

type ImageRef = types.ImageRef

var ImageDetails = types.ImageDetails

func NormalizeImageDetail(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	for _, d := range ImageDetails {
		if v == d {
			return d
		}
	}
	return ""
}

func imageDetailValue(r ImageRef, fallback string) string {
	if d := NormalizeImageDetail(r.Detail); d != "" {
		return d
	}
	return NormalizeImageDetail(fallback)
}

func imageURLValue(r ImageRef) string {
	if r.Data != "" {
		mime := r.MIME
		if mime == "" {
			mime = "image/png"
		}
		return "data:" + mime + ";base64," + r.Data
	}
	return r.URL
}

func imagePresent(r ImageRef) bool { return imageURLValue(r) != "" }

func ImageNames(images []ImageRef) string {
	parts := make([]string, 0, len(images))
	for _, img := range images {
		name := strings.TrimSpace(img.Name)
		if name == "" {
			name = "image"
		}
		parts = append(parts, name)
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, MsgImageNameSep)
}

const DefaultImageMaxBytes = types.DefaultImageMaxBytes

const (
	imageTokensMax   = 1024
	imagePixelLow    = 544 * 544
	imagePixelHigh   = 1300 * 1300
	imagePixelPerTok = float64(imagePixelHigh) / float64(imageTokensMax)
)

func estimateImageTokens(w, h int) int {
	if w <= 0 || h <= 0 {
		return imageTokensMax
	}
	px := float64(w) * float64(h)
	switch {
	case px < imagePixelLow:
		px = imagePixelLow
	case px > imagePixelHigh:
		px = imagePixelHigh
	}
	n := int(math.Round(px / imagePixelPerTok))
	if n > imageTokensMax {
		n = imageTokensMax
	}
	if n < 1 {
		n = 1
	}
	return n
}
