package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"path"
	"strings"

	_ "image/gif" // registers the decoder
	_ "image/png" // registers the decoder

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // registers the decoder
)

// Crop modes for post_photo.
const (
	cropCenter   = "center"   // fill the screen's own format, cutting the edges that do not fit
	crop16x9     = "16:9"     // like center, at 1920x1080 (screens with aspect ratios)
	crop5x4      = "5:4"      // like center, at 1280x1024 (screens with aspect ratios)
	cropOriginal = "original" // keep the photo's shape, at most 1920 on the long side (screens with aspect ratios)
	cropFit      = "fit"      // show the whole photo in the screen's format, with black bars
	cropNone     = "none"     // upload the photo unchanged
)

// originalMax is the longest side of a photo sent in its original shape.
const originalMax = 1920

// maxPixels refuses decoding photos that would use too much memory. Scaling
// a 12-megapixel phone photo takes about 130 MB; 50 megapixels about 450 MB.
const maxPixels = 50_000_000

// prepareSlot lets one photo be prepared at a time, so parallel uploads
// cannot add up their memory use.
var prepareSlot = make(chan struct{}, 1)

// jpegQuality is used when re-encoding prepared photos.
const jpegQuality = 90

type screenSize struct{ W, H int }

func (s screenSize) String() string { return fmt.Sprintf("%dx%d", s.W, s.H) }

// screenFor gives the resolution the Komp app crops photos to for a screen
// model (product_code). Unknown models get the app's default.
func screenFor(model string) screenSize {
	switch model {
	case "ev2b", "ev3":
		return screenSize{1920, 1080}
	default: // ev1, ev2 and unknown
		return screenSize{1280, 1024}
	}
}

func cropMode(s string) (string, error) {
	switch m := strings.ToLower(strings.TrimSpace(s)); m {
	case "":
		return "", nil // decided per screen by photoTarget
	case cropCenter, crop16x9, crop5x4, cropOriginal, cropFit, cropNone:
		return m, nil
	default:
		return "", errors.New("crop must be center, 16:9, 5:4, original, fit or none")
	}
}

// photoTarget decides how a photo is prepared for a screen. k is nil when the
// screen is not found; then the app's default format is used and every
// choice is allowed.
//
// The default (mode "") is original on screens that support aspect ratios,
// which looked best in the app, and center elsewhere. It returns the mode used.
func photoTarget(mode string, k *Komp) (used, prep string, size screenSize, err error) {
	used, prep, size, err = mode, "", screenSize{}, nil
	if mode == "" {
		used = cropCenter
		if k != nil && k.AspectRatios {
			used = cropOriginal
		}
	}
	prep, size, err = photoTargetFor(used, k)
	return used, prep, size, err
}

func photoTargetFor(mode string, k *Komp) (prep string, size screenSize, err error) {
	model := ""
	if k != nil {
		model = k.Model
	}
	switch mode {
	case crop16x9, crop5x4, cropOriginal:
		if k != nil && !k.AspectRatios {
			return "", screenSize{}, fmt.Errorf("this screen shows photos only as %s: use crop center or fit", screenFor(model))
		}
	}
	switch mode {
	case crop16x9:
		return cropCenter, screenSize{1920, 1080}, nil
	case crop5x4:
		return cropCenter, screenSize{1280, 1024}, nil
	case cropOriginal:
		return cropOriginal, screenSize{originalMax, originalMax}, nil
	}
	return mode, screenFor(model), nil
}

// prepareImage turns a photo upright and crops or fits it to the screen, as
// the Komp app does before upload. The result is always a JPEG.
func prepareImage(img Image, mode string, size screenSize) (Image, error) {
	if mode == cropNone {
		return img, nil
	}
	prepareSlot <- struct{}{}
	defer func() { <-prepareSlot }()
	cfg, _, err := image.DecodeConfig(bytes.NewReader(img.Data))
	if err != nil {
		return Image{}, fmt.Errorf("cannot read the photo: %w", err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > maxPixels {
		return Image{}, fmt.Errorf("the photo is %dx%d pixels; at most %d megapixels are accepted", cfg.Width, cfg.Height, maxPixels/1_000_000)
	}
	src, _, err := image.Decode(bytes.NewReader(img.Data))
	if err != nil {
		return Image{}, fmt.Errorf("cannot read the photo: %w", err)
	}
	o := 1
	if img.ContentType == "image/jpeg" {
		o = exifOrientation(img.Data)
	}
	// The photo's size when upright. Rotation is applied after scaling, to
	// the small result, so a phone photo is never copied at full size.
	uw, uh := src.Bounds().Dx(), src.Bounds().Dy()
	if o >= 5 {
		uw, uh = uh, uw
	}

	var dst *image.RGBA
	switch mode {
	case cropOriginal: // keep the shape, never enlarge
		w, h := uw, uh
		if s := max(uw, uh); s > size.W {
			w, h = max(uw*size.W/s, 1), max(uh*size.W/s, 1)
		}
		dst = scaleUpright(src, image.Rect(0, 0, uw, uh), w, h, o)
	case cropFit:
		dst = image.NewRGBA(image.Rect(0, 0, size.W, size.H))
		draw.Draw(dst, dst.Bounds(), image.NewUniform(color.Black), image.Point{}, draw.Src)
		w, h := size.W, uh*size.W/uw
		if h > size.H {
			w, h = uw*size.H/uh, size.H
		}
		w, h = max(w, 1), max(h, 1)
		x, y := (size.W-w)/2, (size.H-h)/2
		part := scaleUpright(src, image.Rect(0, 0, uw, uh), w, h, o)
		draw.Draw(dst, image.Rect(x, y, x+w, y+h), part, image.Point{}, draw.Src)
	default: // center
		r := image.Rect(0, 0, uw, uh)
		if uw*size.H > uh*size.W { // wider than the screen: cut the sides
			w := uh * size.W / size.H
			r.Min.X = (uw - w) / 2
			r.Max.X = r.Min.X + w
		} else { // taller: cut top and bottom
			h := uw * size.H / size.W
			r.Min.Y = (uh - h) / 2
			r.Max.Y = r.Min.Y + h
		}
		dst = scaleUpright(src, r, size.W, size.H, o)
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: jpegQuality}); err != nil {
		return Image{}, err
	}
	name := strings.TrimSuffix(img.Filename, path.Ext(img.Filename))
	if name == "" {
		name = "photo"
	}
	return Image{Data: buf.Bytes(), ContentType: "image/jpeg", Filename: name + ".jpg"}, nil
}

// scaleUpright scales the part r of the upright photo (r in upright
// coordinates) to w x h, and returns it upright.
func scaleUpright(src image.Image, r image.Rectangle, w, h, o int) *image.RGBA {
	tw, th := w, h
	if o >= 5 {
		tw, th = h, w
	}
	tmp := image.NewRGBA(image.Rect(0, 0, tw, th))
	draw.CatmullRom.Scale(tmp, tmp.Bounds(), src, toSource(r, src.Bounds(), o), draw.Src, nil)
	return orient(tmp, o)
}

// toSource maps a rectangle in upright coordinates back to the stored photo.
func toSource(r, b image.Rectangle, o int) image.Rectangle {
	W, H := b.Dx(), b.Dy()
	inv := func(x, y int) (int, int) {
		switch o {
		case 2:
			return W - x, y
		case 3:
			return W - x, H - y
		case 4:
			return x, H - y
		case 5:
			return y, x
		case 6:
			return y, H - x
		case 7:
			return W - y, H - x
		case 8:
			return W - y, x
		}
		return x, y
	}
	x0, y0 := inv(r.Min.X, r.Min.Y)
	x1, y1 := inv(r.Max.X, r.Max.Y)
	return image.Rect(x0, y0, x1, y1).Add(b.Min) // Rect normalises the corners
}

// exifOrientation reads the EXIF orientation (1-8) from a JPEG, or 1 when
// there is none.
func exifOrientation(data []byte) int {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return 1
	}
	for i := 2; i+4 <= len(data); {
		if data[i] != 0xFF {
			return 1
		}
		marker := data[i+1]
		if marker == 0xDA || marker == 0xD9 { // start of scan or end: no EXIF before the image data
			return 1
		}
		n := int(binary.BigEndian.Uint16(data[i+2:]))
		if n < 2 || i+2+n > len(data) {
			return 1
		}
		seg := data[i+4 : i+2+n]
		if marker == 0xE1 && len(seg) > 6 && string(seg[:6]) == "Exif\x00\x00" {
			return tiffOrientation(seg[6:])
		}
		i += 2 + n
	}
	return 1
}

func tiffOrientation(t []byte) int {
	if len(t) < 8 {
		return 1
	}
	var bo binary.ByteOrder
	switch string(t[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return 1
	}
	off := int(bo.Uint32(t[4:]))
	if off < 8 || off+2 > len(t) {
		return 1
	}
	count := int(bo.Uint16(t[off:]))
	for k := 0; k < count; k++ {
		e := off + 2 + 12*k
		if e+12 > len(t) {
			return 1
		}
		if bo.Uint16(t[e:]) == 0x0112 && bo.Uint16(t[e+2:]) == 3 { // Orientation, SHORT
			if o := int(bo.Uint16(t[e+8:])); o >= 1 && o <= 8 {
				return o
			}
			return 1
		}
	}
	return 1
}

// orient applies an EXIF orientation so the photo is upright.
func orient(rgba *image.RGBA, o int) *image.RGBA {
	if o <= 1 || o > 8 {
		return rgba
	}
	b := rgba.Bounds()
	w, h := b.Dx(), b.Dy()
	dw, dh := w, h
	if o >= 5 { // 5-8 swap width and height
		dw, dh = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var dx, dy int
			switch o {
			case 2: // mirrored
				dx, dy = w-1-x, y
			case 3: // rotated 180
				dx, dy = w-1-x, h-1-y
			case 4: // mirrored vertically
				dx, dy = x, h-1-y
			case 5: // transposed
				dx, dy = y, x
			case 6: // rotated 90 clockwise to be upright
				dx, dy = h-1-y, x
			case 7: // transversed
				dx, dy = h-1-y, w-1-x
			case 8: // rotated 90 counter-clockwise to be upright
				dx, dy = y, w-1-x
			}
			si, di := rgba.PixOffset(b.Min.X+x, b.Min.Y+y), dst.PixOffset(dx, dy)
			copy(dst.Pix[di:di+4], rgba.Pix[si:si+4])
		}
	}
	return dst
}
