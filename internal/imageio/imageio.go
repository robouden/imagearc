// Package imageio decodes images (with an exiftool fallback for RAW files) and
// produces downscaled JPEG previews for thumbnails and AI captioning.
package imageio

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	_ "image/png"

	_ "golang.org/x/image/tiff"
	"os"
	"os/exec"
	"path/filepath"

	"golang.org/x/image/draw"
)

// Decode decodes an image, falling back to the embedded preview for RAW or
// otherwise-undecodable files via exiftool.
func Decode(path string) (image.Image, error) {
	if f, err := os.Open(path); err == nil {
		img, _, derr := image.Decode(f)
		f.Close()
		if derr == nil {
			return img, nil
		}
	}
	b, err := RawPreview(path)
	if err != nil {
		return nil, fmt.Errorf("cannot decode %s", filepath.Base(path))
	}
	return jpeg.Decode(bytes.NewReader(b))
}

// RawPreview extracts an embedded JPEG preview via exiftool.
func RawPreview(path string) ([]byte, error) {
	for _, tag := range []string{"-PreviewImage", "-JpgFromRaw", "-ThumbnailImage"} {
		if b, err := exec.Command("exiftool", "-b", tag, path).Output(); err == nil && len(b) > 0 {
			return b, nil
		}
	}
	return nil, fmt.Errorf("no embedded preview in %s", filepath.Base(path))
}

// Resize scales img so its longest edge is at most maxEdge (never upscales).
func Resize(img image.Image, maxEdge int) image.Image {
	b := img.Bounds()
	long := max(b.Dx(), b.Dy())
	if long <= maxEdge {
		return img
	}
	scale := float64(maxEdge) / float64(long)
	dst := image.NewRGBA(image.Rect(0, 0, max(1, int(float64(b.Dx())*scale)), max(1, int(float64(b.Dy())*scale))))
	draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Over, nil)
	return dst
}

// PreviewJPEG returns a JPEG of the image at path, downscaled so its longest
// edge is at most maxEdge.
func PreviewJPEG(path string, maxEdge, quality int) ([]byte, error) {
	img, err := Decode(path)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, Resize(img, maxEdge), &jpeg.Options{Quality: quality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
