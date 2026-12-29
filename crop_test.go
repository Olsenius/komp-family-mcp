package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

var (
	red   = color.RGBA{255, 0, 0, 255}
	green = color.RGBA{0, 255, 0, 255}
	blue  = color.RGBA{0, 0, 255, 255}
)

// stripes makes a w x h image whose columns (or rows, when vertical) are split
// into the given colours in equal parts.
func stripes(w, h int, vertical bool, cols ...color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := x * len(cols) / w
			if vertical {
				i = y * len(cols) / h
			}
			img.SetRGBA(x, y, cols[i])
		}
	}
	return img
}

func encodePNG(t *testing.T, img image.Image) Image {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return Image{Data: buf.Bytes(), ContentType: "image/png", Filename: "ferie.png"}
}

// jpegWithOrientation encodes img as a JPEG carrying an EXIF orientation.
func jpegWithOrientation(t *testing.T, img image.Image, o uint16, bo binary.ByteOrder) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	tiff := make([]byte, 8+2+12+4)
	if bo == binary.LittleEndian {
		copy(tiff, "II")
	} else {
		copy(tiff, "MM")
	}
	bo.PutUint16(tiff[2:], 42)
	bo.PutUint32(tiff[4:], 8)
	bo.PutUint16(tiff[8:], 1)       // one entry
	bo.PutUint16(tiff[10:], 0x0112) // Orientation
	bo.PutUint16(tiff[12:], 3)      // SHORT
	bo.PutUint32(tiff[14:], 1)      // count
	bo.PutUint16(tiff[18:], o)      // value
	seg := append([]byte("Exif\x00\x00"), tiff...)
	app1 := []byte{0xFF, 0xE1, 0, 0}
	binary.BigEndian.PutUint16(app1[2:], uint16(len(seg)+2))
	data := buf.Bytes()
	out := append([]byte{}, data[:2]...) // SOI
	out = append(out, app1...)
	out = append(out, seg...)
	return append(out, data[2:]...)
}

func decode(t *testing.T, img Image) image.Image {
	t.Helper()
	if img.ContentType != "image/jpeg" {
		t.Fatalf("content type %s", img.ContentType)
	}
	out, err := jpeg.Decode(bytes.NewReader(img.Data))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// near reports whether the pixel is close to c (JPEG is lossy).
func near(t *testing.T, img image.Image, x, y int, c color.RGBA) {
	t.Helper()
	r, g, b, _ := img.At(x, y).RGBA()
	d := func(a uint32, b uint8) int { return int(a>>8) - int(b) }
	if abs(d(r, c.R)) > 40 || abs(d(g, c.G)) > 40 || abs(d(b, c.B)) > 40 {
		t.Fatalf("pixel %d,%d is %d,%d,%d, want about %v", x, y, r>>8, g>>8, b>>8, c)
	}
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func TestScreenFor(t *testing.T) {
	for model, want := range map[string]screenSize{
		"ev1": {1280, 1024}, "ev2": {1280, 1024}, "ev2b": {1920, 1080}, "ev3": {1920, 1080}, "": {1280, 1024}, "ev9": {1280, 1024},
	} {
		if got := screenFor(model); got != want {
			t.Errorf("%q: %v, want %v", model, got, want)
		}
	}
}

func TestCropCenterCutsTheSides(t *testing.T) {
	// 400x100 is much wider than 16:9: only the green middle remains.
	in := encodePNG(t, stripes(400, 100, false, red, green, green, blue))
	out, err := prepareImage(in, cropCenter, screenSize{1920, 1080})
	if err != nil {
		t.Fatal(err)
	}
	if out.Filename != "ferie.jpg" {
		t.Fatalf("filename %s", out.Filename)
	}
	img := decode(t, out)
	if b := img.Bounds(); b.Dx() != 1920 || b.Dy() != 1080 {
		t.Fatalf("size %v", b)
	}
	for _, p := range [][2]int{{2, 2}, {1917, 2}, {2, 1077}, {1917, 1077}, {960, 540}} {
		near(t, img, p[0], p[1], green)
	}
}

func TestCropCenterCutsTopAndBottom(t *testing.T) {
	// A portrait photo: the middle band is kept.
	in := encodePNG(t, stripes(300, 900, true, red, green, green, blue))
	img := decode(t, must(prepareImage(in, cropCenter, screenSize{1280, 1024})))
	near(t, img, 640, 3, green)
	near(t, img, 640, 1020, green)
}

func TestCropFitKeepsTheWholePhoto(t *testing.T) {
	in := encodePNG(t, stripes(300, 900, true, red, green, green, blue))
	img := decode(t, must(prepareImage(in, cropFit, screenSize{1920, 1080})))
	near(t, img, 5, 540, color.RGBA{0, 0, 0, 255})    // bar
	near(t, img, 1914, 540, color.RGBA{0, 0, 0, 255}) // bar
	near(t, img, 960, 5, red)                         // the top is still there
	near(t, img, 960, 1074, blue)                     // and the bottom
}

func TestCropNoneLeavesThePhoto(t *testing.T) {
	in := encodePNG(t, stripes(10, 10, false, red))
	out := must(prepareImage(in, cropNone, screenSize{1920, 1080}))
	if !bytes.Equal(out.Data, in.Data) || out.ContentType != "image/png" || out.Filename != "ferie.png" {
		t.Fatalf("changed: %+v", out.Filename)
	}
}

func TestExifOrientation(t *testing.T) {
	wide := stripes(200, 100, false, red, blue)
	for _, bo := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
		for o := uint16(1); o <= 8; o++ {
			if got := exifOrientation(jpegWithOrientation(t, wide, o, bo)); got != int(o) {
				t.Fatalf("%v orientation %d: got %d", bo, o, got)
			}
		}
	}
	var plain bytes.Buffer
	jpeg.Encode(&plain, wide, nil)
	for _, data := range [][]byte{plain.Bytes(), nil, []byte("not a jpeg"), {0xFF, 0xD8, 0xFF, 0xE1, 0xFF, 0xFF}} {
		if got := exifOrientation(data); got != 1 {
			t.Fatalf("got %d without EXIF", got)
		}
	}
}

func TestOrient(t *testing.T) {
	// Left half red, right half blue, 4x2.
	src := stripes(4, 2, false, red, blue)
	cases := map[int]struct {
		w, h        int
		first, last color.RGBA // pixel 0,0 and the last pixel
	}{
		1: {4, 2, red, blue},
		2: {4, 2, blue, red},
		3: {4, 2, blue, red},
		4: {4, 2, red, blue},
		5: {2, 4, red, blue},
		6: {2, 4, red, blue},
		7: {2, 4, blue, red},
		8: {2, 4, blue, red},
	}
	for o, c := range cases {
		out := orient(src, o)
		b := out.Bounds()
		if b.Dx() != c.w || b.Dy() != c.h {
			t.Fatalf("orientation %d: size %v", o, b)
		}
		if out.At(0, 0) != color.Color(c.first) || out.At(b.Dx()-1, b.Dy()-1) != color.Color(c.last) {
			t.Fatalf("orientation %d: corners %v %v", o, out.At(0, 0), out.At(b.Dx()-1, b.Dy()-1))
		}
	}
	// 6 rotates clockwise: the left (red) column ends up on top.
	out := orient(stripes(4, 2, false, red, blue), 6)
	if out.At(1, 0) != color.Color(red) || out.At(0, 3) != color.Color(blue) {
		t.Fatal("orientation 6 is not a clockwise turn")
	}
}

func TestPrepareTurnsPhonePhotosUpright(t *testing.T) {
	// Stored sideways (wide) with orientation 6: upright it is tall, so fit gives bars at the sides.
	data := jpegWithOrientation(t, stripes(400, 200, false, red, blue), 6, binary.BigEndian)
	img := decode(t, must(prepareImage(Image{Data: data, ContentType: "image/jpeg", Filename: "IMG_1.jpg"}, cropFit, screenSize{1920, 1080})))
	near(t, img, 5, 540, color.RGBA{0, 0, 0, 255})
	near(t, img, 960, 10, red)
	near(t, img, 960, 1070, blue)
}

func TestPrepareRefusesHugePhotos(t *testing.T) {
	// A GIF header claiming 65535x65535 pixels.
	gif := append([]byte("GIF89a"), 0xFF, 0xFF, 0xFF, 0xFF, 0, 0, 0)
	if _, err := prepareImage(Image{Data: gif, ContentType: "image/gif"}, cropCenter, screenSize{1920, 1080}); err == nil {
		t.Fatal("accepted a huge photo")
	}
}

func TestCropMode(t *testing.T) {
	for in, want := range map[string]string{"": "", " Center ": cropCenter, "fit": cropFit, "NONE": cropNone} {
		if got, err := cropMode(in); err != nil || got != want {
			t.Fatalf("%q: %q %v", in, got, err)
		}
	}
	if _, err := cropMode("stretch"); err == nil {
		t.Fatal("accepted stretch")
	}
}

func must(img Image, err error) Image {
	if err != nil {
		panic(err)
	}
	return img
}

func TestPrepareAllOrientations(t *testing.T) {
	// Stored 400x200 with four colour bands; each orientation must come out
	// like orient() turns the same picture, both for fit and center.
	stored := stripes(400, 200, false, red, green, blue, color.RGBA{255, 255, 0, 255})
	for o := 1; o <= 8; o++ {
		want := orient(stripes(400, 200, false, red, green, blue, color.RGBA{255, 255, 0, 255}), o)
		data := jpegWithOrientation(t, stored, uint16(o), binary.LittleEndian)
		in := Image{Data: data, ContentType: "image/jpeg", Filename: "a.jpg"}

		img := decode(t, must(prepareImage(in, cropFit, screenSize{1000, 1000})))
		wb := want.Bounds()
		w, h := 1000, wb.Dy()*1000/wb.Dx()
		if h > 1000 {
			w, h = wb.Dx()*1000/wb.Dy(), 1000
		}
		x0, y0 := (1000-w)/2, (1000-h)/2
		for _, f := range [][2]float64{{0.1, 0.1}, {0.9, 0.1}, {0.1, 0.9}, {0.9, 0.9}, {0.4, 0.6}} {
			c := want.RGBAAt(int(f[0]*float64(wb.Dx())), int(f[1]*float64(wb.Dy())))
			near(t, img, x0+int(f[0]*float64(w)), y0+int(f[1]*float64(h)), c)
		}

		// center on a square screen keeps the middle square of the upright photo.
		img = decode(t, must(prepareImage(in, cropCenter, screenSize{500, 500})))
		side := min(wb.Dx(), wb.Dy())
		ox, oy := (wb.Dx()-side)/2, (wb.Dy()-side)/2
		for _, f := range [][2]float64{{0.1, 0.1}, {0.9, 0.9}, {0.1, 0.9}, {0.9, 0.1}} {
			c := want.RGBAAt(ox+int(f[0]*float64(side)), oy+int(f[1]*float64(side)))
			near(t, img, int(f[0]*500), int(f[1]*500), c)
		}
	}
}

func TestSupportsAspectRatios(t *testing.T) {
	for _, c := range []struct {
		model, version string
		want           bool
	}{
		{"ev2b", "3.0.0", true},
		{"ev3", "v3.12", true},
		{"ev2", "10.1.0", true},
		{"ev2b", "2.9.9", false},
		{"ev1", "4.0.0", false},
		{"ev2b", "", false},
		{"", "3.1.0", true},
	} {
		if got := supportsAspectRatios(c.model, c.version); got != c.want {
			t.Errorf("%s %s: %t", c.model, c.version, got)
		}
	}
}

func TestPhotoTarget(t *testing.T) {
	newScreen := &Komp{Model: "ev2b", AspectRatios: true}
	oldScreen := &Komp{Model: "ev2", AspectRatios: false}
	for _, c := range []struct {
		mode string
		k    *Komp
		prep string
		size screenSize
	}{
		{cropCenter, newScreen, cropCenter, screenSize{1920, 1080}},
		{cropCenter, oldScreen, cropCenter, screenSize{1280, 1024}},
		{crop16x9, newScreen, cropCenter, screenSize{1920, 1080}},
		{crop5x4, newScreen, cropCenter, screenSize{1280, 1024}},
		{cropOriginal, newScreen, cropOriginal, screenSize{originalMax, originalMax}},
		{crop16x9, nil, cropCenter, screenSize{1920, 1080}},
		{cropFit, oldScreen, cropFit, screenSize{1280, 1024}},
		{cropNone, oldScreen, cropNone, screenSize{1280, 1024}},
	} {
		_, prep, size, err := photoTarget(c.mode, c.k)
		if err != nil || prep != c.prep || size != c.size {
			t.Errorf("%s: %s %v %v", c.mode, prep, size, err)
		}
	}
	for _, m := range []string{crop16x9, crop5x4, cropOriginal} {
		if _, _, _, err := photoTarget(m, oldScreen); err == nil {
			t.Errorf("%s accepted on a screen without aspect ratios", m)
		}
	}
}

func TestPhotoTargetDefault(t *testing.T) {
	for _, c := range []struct {
		k    *Komp
		used string
	}{
		{&Komp{Model: "ev2b", AspectRatios: true}, cropOriginal},
		{&Komp{Model: "ev2", AspectRatios: false}, cropCenter},
		{nil, cropCenter},
	} {
		used, _, _, err := photoTarget("", c.k)
		if err != nil || used != c.used {
			t.Errorf("%+v: %s %v", c.k, used, err)
		}
	}
}

func TestCropOriginalKeepsTheShape(t *testing.T) {
	for _, c := range []struct {
		w, h, ww, wh int
	}{
		{2400, 1800, 1920, 1440},
		{1536, 2040, 1445, 1920},
		{300, 400, 300, 400}, // small photos are not enlarged
	} {
		in := encodePNG(t, stripes(c.w, c.h, false, red, blue))
		b := decode(t, must(prepareImage(in, cropOriginal, screenSize{originalMax, originalMax}))).Bounds()
		if b.Dx() != c.ww || b.Dy() != c.wh {
			t.Errorf("%dx%d: got %v, want %dx%d", c.w, c.h, b, c.ww, c.wh)
		}
	}
	// Turned upright first: stored wide, shown tall.
	data := jpegWithOrientation(t, stripes(400, 200, false, red, blue), 6, binary.BigEndian)
	b := decode(t, must(prepareImage(Image{Data: data, ContentType: "image/jpeg"}, cropOriginal, screenSize{originalMax, originalMax}))).Bounds()
	if b.Dx() != 200 || b.Dy() != 400 {
		t.Fatalf("rotated: %v", b)
	}
}
