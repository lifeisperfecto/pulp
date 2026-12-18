package pulp

import (
	"bytes"
	"image"
	"image/jpeg"
	_ "image/png"
	"io"

	"github.com/bradfitz/resizejpeg"
	"github.com/nfnt/resize"
	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

const thumbnailSize = 300

func generateThumbnail(r io.Reader) ([]byte, error) {
	thumb, err := decodeThumbnail(r)
	if err != nil {
		return nil, err
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, thumb, &jpeg.Options{Quality: 75}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func decodeThumbnail(r io.Reader) (image.Image, error) {
	// Archive entries may not be seekable, so replay the bytes read by DecodeConfig.
	var header bytes.Buffer
	cfg, format, err := image.DecodeConfig(io.TeeReader(r, &header))
	if err != nil {
		return nil, err
	}
	r = io.MultiReader(&header, r)

	// Decode JPEGs at a reduced resolution to save memory.
	if format == "jpeg" {
		w, h := thumbnailDimensions(cfg.Width, cfg.Height)
		return resizejpeg.DecodeThumbnail(r, w, h, &resizejpeg.ResizeOptions{
			ThumbnailHeadroom: 2,    // Process less pixels than the default which saves memory.
			AllowFullDecode:   true, // Support more JPEG types at cost of more memory in those cases.
		})
	}

	img, _, err := image.Decode(r)
	if err != nil {
		return nil, err
	}
	return resize.Thumbnail(thumbnailSize, thumbnailSize, img, resize.Bicubic), nil
}

func thumbnailDimensions(w, h int) (int, int) {
	// Match the dimensions calculated by resize.Thumbnail.
	if w > thumbnailSize {
		h = max(1, h*thumbnailSize/w)
		w = thumbnailSize
	}
	if h > thumbnailSize {
		w = max(1, w*thumbnailSize/h)
		h = thumbnailSize
	}
	return w, h
}
