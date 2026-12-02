package image

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/LaoQi/battlelab/tools/types"
)

type Config struct {
	Workspace func() string
	Home      string
	MaxBytes  int
	Resize    bool
	Detail    string
}

type Tool struct {
	workspace func() string
	home      string
	maxBytes  int
	resize    bool
	detail    string
}

func New(cfg Config) *Tool {
	maxBytes := cfg.MaxBytes
	if maxBytes <= 0 {
		maxBytes = types.DefaultImageMaxBytes
	}
	return &Tool{
		workspace: cfg.Workspace,
		home:      cfg.Home,
		maxBytes:  maxBytes,
		resize:    cfg.Resize,
		detail:    normalizeImageDetail(cfg.Detail),
	}
}

func (t *Tool) Name() string { return "read_image" }

func (t *Tool) Definition() types.ToolDef {
	return toolDef(t.Name(), toolDesc(), readImageParams())
}

type readArgs struct {
	Path   string       `json:"path"`
	Detail string       `json:"detail"`
	Region *ImageRegion `json:"region"`
}

func (t *Tool) Invoke(_ context.Context, argsJSON string) types.ToolResult {
	var args readArgs
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return types.ToolResult{Text: fmt.Sprintf(types.MsgParseArgs, err)}
	}
	res, err := t.read(args)
	if err != nil {
		return types.ToolResult{Text: types.MsgErrPrefix + err.Error()}
	}
	return res
}

func (t *Tool) read(args readArgs) (types.ToolResult, error) {
	path := strings.TrimSpace(args.Path)
	if path == "" {
		return types.ToolResult{}, fmt.Errorf(MsgImagePathEmpty)
	}
	detail := t.detail
	if raw := strings.TrimSpace(args.Detail); raw != "" {
		d := normalizeImageDetail(raw)
		if d == "" {
			return types.ToolResult{}, fmt.Errorf(MsgBadDetail, raw)
		}
		detail = d
	}
	full := t.resolvePath(path)
	info, err := os.Stat(full)
	if err != nil {
		return types.ToolResult{}, fmt.Errorf(MsgImageNotFound, path)
	}
	if !info.Mode().IsRegular() {
		return types.ToolResult{}, fmt.Errorf(MsgImageNotFile, path)
	}
	if info.Size() > int64(t.maxBytes) {
		return types.ToolResult{}, fmt.Errorf(MsgImageTooLarge, filepath.Base(full), t.maxBytes)
	}
	raw, err := os.ReadFile(full)
	if err != nil {
		return types.ToolResult{}, fmt.Errorf(MsgImageReadFail, path, err)
	}
	mime := SniffImageMIME(raw)
	if mime == "" {
		return types.ToolResult{}, fmt.Errorf(MsgImageBadFormat, filepath.Base(full))
	}
	origW, origH := ImageDimensions(raw, mime)
	var data []byte
	var used ImageRegion
	if args.Region != nil {
		out, u, err := CropImage(raw, mime, *args.Region, detail, t.resize)
		if err != nil {
			return types.ToolResult{}, regionError(err, raw, mime)
		}
		data, used = out, u
	} else {
		data = MaybeResizeImage(raw, mime, detail, t.resize)
	}
	w, h := ImageDimensions(data, mime)
	name := filepath.Base(full)
	ref := types.ImageRef{
		MIME:   mime,
		Data:   base64.StdEncoding.EncodeToString(data),
		Name:   name,
		Bytes:  len(data),
		Width:  w,
		Height: h,
		Detail: detail,
	}
	if args.Region != nil {
		text := fmt.Sprintf(MsgReadImageRegionFmt, name, dimensionsText(origW, origH), used.X, used.Y, used.Width, used.Height, dimensionsText(w, h), formatBytes(len(data)))
		return types.ToolResult{Text: text, Images: []types.ImageRef{ref}}, nil
	}
	if w != origW || h != origH {
		return types.ToolResult{Text: fmt.Sprintf(MsgReadImageScaledFmt, name, dimensionsText(w, h), formatBytes(len(data)), dimensionsText(origW, origH)), Images: []types.ImageRef{ref}}, nil
	}
	return types.ToolResult{Text: fmt.Sprintf(MsgReadImageFmt, name, dimensionsText(w, h), formatBytes(len(data))), Images: []types.ImageRef{ref}}, nil
}

func regionError(err error, raw []byte, mime string) error {
	switch {
	case errors.Is(err, ErrImageRegionUnsupported):
		return fmt.Errorf(MsgRegionUnsupported)
	case errors.Is(err, ErrImageRegionInvalid):
		return fmt.Errorf(MsgRegionInvalid)
	case errors.Is(err, ErrImageRegionEmpty):
		w, h := ImageDimensions(raw, mime)
		return fmt.Errorf(MsgRegionOutside, dimensionsText(w, h))
	}
	return fmt.Errorf(MsgRegionCropFail, err)
}

func (t *Tool) resolvePath(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home := t.home
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		if p == "~" {
			return filepath.Clean(home)
		}
		return filepath.Clean(filepath.Join(home, p[2:]))
	}
	if !filepath.IsAbs(p) && t.workspace != nil {
		if base := t.workspace(); base != "" {
			return filepath.Clean(filepath.Join(base, p))
		}
	}
	return filepath.Clean(p)
}

func dimensionsText(w, h int) string {
	if w <= 0 || h <= 0 {
		return MsgImageSizeUnknown
	}
	return fmt.Sprintf("%d×%d", w, h)
}

func formatBytes(n int) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1fG", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1fM", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1fk", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%dB", n)
}

func toolDef(name, desc, params string) types.ToolDef {
	return types.ToolDef{Type: "function", Function: types.ToolFunction{
		Name:        name,
		Description: desc,
		Parameters:  json.RawMessage(params),
	}}
}

func normalizeImageDetail(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	for _, d := range types.ImageDetails {
		if v == d {
			return v
		}
	}
	return ""
}
