package attachment

import (
	"bytes"
	"fmt"
	"image"
	_ "image/gif"  // register gif for image.DecodeConfig / image.Decode
	_ "image/jpeg" // register jpeg
	_ "image/png"  // register png
	"slices"

	"golang.org/x/image/webp"
)

func init() {
	// The stdlib registers png/jpeg/gif via blank imports; webp is not
	// self-registering, so register it here so image.DecodeConfig and
	// image.Decode recognise it.
	image.RegisterFormat("webp", "RIFF????WEBP", webp.Decode, webp.DecodeConfig)
}

// formatFor maps a media type to the reflect format name returned by
// image.DecodeConfig, or "" for unsupported types.
func formatFor(mt ImageMediaType) string {
	switch mt {
	case MediaTypePNG:
		return "png"
	case MediaTypeJPEG:
		return "jpeg"
	case MediaTypeWebP:
		return "webp"
	case MediaTypeGIF:
		return "gif"
	default:
		return ""
	}
}

// validateImage applies the deployment policy to one image without persisting
// it: supported media type, byte cap, decodable raster, pixel cap, and
// declared-vs-decoded media type agreement.
func validateImage(limits Limits, input SaveImage) error {
	declared := formatFor(input.MediaType)
	if declared == "" || !slices.Contains(limits.MediaTypes, input.MediaType) {
		return &Error{Code: CodeUnsupportedType, Msg: fmt.Sprintf("image type %q is not accepted by this deployment", input.MediaType)}
	}
	if len(input.Data) == 0 {
		return &Error{Code: CodeInvalidImage, Msg: "image data is empty"}
	}
	if len(input.Data) > limits.MaxImageBytes {
		return &Error{Code: CodeImageTooLarge, Msg: fmt.Sprintf("image exceeds the configured byte limit (%d > %d)", len(input.Data), limits.MaxImageBytes)}
	}

	cfg, format, err := image.DecodeConfig(bytes.NewReader(input.Data))
	if err != nil {
		return &Error{Code: CodeInvalidImage, Msg: "image does not decode as a raster", Err: err}
	}
	if format != declared {
		return &Error{Code: CodeImageTypeMismatch, Msg: fmt.Sprintf("declared %s but decoded as %s", input.MediaType, format)}
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > limits.MaxImagePixels/cfg.Height {
		return &Error{Code: CodeImageTooManyPixels, Msg: fmt.Sprintf("image dimensions exceed the limit of %d pixels", limits.MaxImagePixels)}
	}
	// Reject oversized headers before allocating a pixel buffer. A full
	// decode still verifies that the admitted raster is complete.
	if _, _, err := image.Decode(bytes.NewReader(input.Data)); err != nil {
		return &Error{Code: CodeInvalidImage, Msg: "image does not decode as a raster", Err: err}
	}
	return nil
}
