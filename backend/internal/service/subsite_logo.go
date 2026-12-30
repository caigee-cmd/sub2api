package service

import (
	"bytes"
	"encoding/base64"
	"image/png"
	"strings"
)

const (
	subsitePNGPrefix   = "data:image/png;base64,"
	maxSubsitePNG      = 300 << 10
	maxSubsiteLogoSide = 256
)

// The browser converts local uploads to a small PNG. Re-encode the pixels on
// the server to discard metadata, animation frames and any trailing content.
// Remote links are displayed by the browser; the server never fetches them.
func normalizeSubsiteLogo(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	data, inline := strings.CutPrefix(raw, subsitePNGPrefix)
	if !inline {
		if publicAsset(raw) {
			return raw, nil
		}
		return "", ErrSubsiteLogoInvalid
	}
	if len(data) > base64.StdEncoding.EncodedLen(maxSubsitePNG) {
		return "", ErrSubsiteLogoInvalid
	}
	buf, err := base64.StdEncoding.Strict().DecodeString(data)
	if err != nil || len(buf) > maxSubsitePNG {
		return "", ErrSubsiteLogoInvalid
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(buf))
	if err != nil || cfg.Width > maxSubsiteLogoSide || cfg.Height > maxSubsiteLogoSide {
		return "", ErrSubsiteLogoInvalid
	}
	img, err := png.Decode(bytes.NewReader(buf))
	if err != nil {
		return "", ErrSubsiteLogoInvalid
	}
	var sanitized bytes.Buffer
	if err := png.Encode(&sanitized, img); err != nil || sanitized.Len() > maxSubsitePNG {
		return "", ErrSubsiteLogoInvalid
	}
	return subsitePNGPrefix + base64.StdEncoding.EncodeToString(sanitized.Bytes()), nil
}
