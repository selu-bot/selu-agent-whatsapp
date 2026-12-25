package media

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/color/palette"
	"image/gif"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"

	"selu-agent-whatsapp/internal/contract"
	"selu-agent-whatsapp/internal/link"
)

var lim = Limits{MaxBytes: 16 << 20, MaxDecodeBytes: 48 << 20}

func code(f *contract.Failure) string {
	if f == nil {
		return ""
	}
	return f.Code
}

// picture is w × h in one colour; alpha below 255 makes it see-through.
func picture(w, h int, c color.NRGBA) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c.R, c.G, c.B, c.A
	}
	return img
}

func pngOf(t *testing.T, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func jpegOf(t *testing.T, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// decoded reads what was made as the JPEG it says it is.
func decoded(t *testing.T, data []byte) image.Image {
	t.Helper()
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("not a JPEG: %v", err)
	}
	return img
}

func near(c color.Color, r, g, b int) bool {
	cr, cg, cb, _ := c.RGBA()
	d := func(a uint32, b int) bool { x := int(a>>8) - b; return x > -12 && x < 12 }
	return d(cr, r) && d(cg, g) && d(cb, b)
}

func TestAJPEGGoesOutAsItIs(t *testing.T) {
	data := jpegOf(t, picture(640, 480, color.NRGBA{200, 30, 30, 255}))
	out, fail := Prepare(In{Data: data, Filename: "holiday.jpeg", MimeType: "application/octet-stream"}, false, lim)
	if fail != nil {
		t.Fatal(fail)
	}
	f := out.File
	if f.Kind != link.FilePicture || f.MimeType != "image/jpeg" || !bytes.Equal(f.Data, data) || out.ConvertedFrom != "" {
		t.Errorf("kind %s, type %s, converted from %q, same bytes %v", f.Kind, f.MimeType, out.ConvertedFrom, bytes.Equal(f.Data, data))
	}
	if f.Width != 640 || f.Height != 480 || f.Name != "holiday.jpeg" {
		t.Errorf("%d × %d, %q", f.Width, f.Height, f.Name)
	}
	thumb := decoded(t, f.Thumbnail)
	if b := thumb.Bounds(); b.Dx() != 96 || b.Dy() != 72 || !near(thumb.At(40, 40), 200, 30, 30) {
		t.Errorf("preview %v, %v", b, thumb.At(40, 40))
	}
	if len(f.Thumbnail) > 8<<10 {
		t.Errorf("the preview is %d bytes", len(f.Thumbnail))
	}
}

// What image generation makes is a PNG.
func TestAPNGBecomesAJPEG(t *testing.T) {
	data := pngOf(t, picture(1024, 1024, color.NRGBA{20, 120, 220, 255}))
	out, fail := Prepare(In{Data: data, Filename: "generated-image.png", MimeType: "image/png"}, false, lim)
	if fail != nil {
		t.Fatal(fail)
	}
	f := out.File
	if f.Kind != link.FilePicture || f.MimeType != "image/jpeg" || out.ConvertedFrom != "image/png" || f.Name != "generated-image.jpg" {
		t.Errorf("%s %s from %q as %q", f.Kind, f.MimeType, out.ConvertedFrom, f.Name)
	}
	img := decoded(t, f.Data)
	if b := img.Bounds(); b.Dx() != 1024 || b.Dy() != 1024 || f.Width != 1024 || f.Height != 1024 || !near(img.At(500, 500), 20, 120, 220) {
		t.Errorf("%v, %v", b, img.At(500, 500))
	}
	if len(f.Thumbnail) == 0 {
		t.Error("no preview")
	}
}

// JPEG has no transparency: what is see-through is shown on white, not
// on black.
func TestTransparencyComesOutWhite(t *testing.T) {
	img := picture(64, 64, color.NRGBA{0, 0, 0, 0})
	for y := 0; y < 64; y++ {
		for x := 0; x < 32; x++ {
			img.SetNRGBA(x, y, color.NRGBA{0, 160, 0, 255})
		}
	}
	out, fail := Prepare(In{Data: pngOf(t, img), Filename: "logo.png"}, false, lim)
	if fail != nil {
		t.Fatal(fail)
	}
	got := decoded(t, out.File.Data)
	if !near(got.At(50, 30), 255, 255, 255) || !near(got.At(10, 30), 0, 160, 0) {
		t.Errorf("see-through part %v, green part %v", got.At(50, 30), got.At(10, 30))
	}
	if thumb := decoded(t, out.File.Thumbnail); !near(thumb.At(60, 30), 255, 255, 255) {
		t.Errorf("preview: see-through part %v", thumb.At(60, 30))
	}
	// Half see-through red on white is light red.
	half, fail := Prepare(In{Data: pngOf(t, picture(16, 16, color.NRGBA{255, 0, 0, 128}))}, false, lim)
	if fail != nil || !near(decoded(t, half.File.Data).At(8, 8), 255, 127, 127) {
		t.Errorf("half see-through: %v %v", fail, decoded(t, half.File.Data).At(8, 8))
	}
}

func TestWebPBecomesAJPEG(t *testing.T) {
	for name, fixture := range map[string]string{
		"lossless, see-through": "UklGRiAAAABXRUJQVlA4TBQAAAAvB0ABEAcQ/Y8CBgCC8L9tIqL/IQ==",
		"lossy":                 "UklGRlIAAABXRUJQVlA4IEYAAADwAQCdASoIAAYAAUAmJagCdGuAAsz2uJQA/vEj/q7mj88W2bBxkE/8n/0sP+VFmv6Kf0sP+VFmv/+Rx/8iiWB6wL4ySAAA",
	} {
		data, err := base64.StdEncoding.DecodeString(fixture)
		if err != nil {
			t.Fatal(err)
		}
		out, fail := Prepare(In{Data: data, Filename: "photo.webp", MimeType: "image/webp"}, false, lim)
		if fail != nil {
			t.Fatalf("%s: %v", name, fail)
		}
		f := out.File
		if f.Kind != link.FilePicture || f.MimeType != "image/jpeg" || out.ConvertedFrom != "image/webp" || f.Width != 8 || f.Height != 6 || f.Name != "photo.jpg" {
			t.Errorf("%s: %s %s from %q, %d × %d, %q", name, f.Kind, f.MimeType, out.ConvertedFrom, f.Width, f.Height, f.Name)
		}
		decoded(t, f.Data)
	}
}

func TestOfAnAnimationTheFirstFrameIsSent(t *testing.T) {
	frame := func(c color.Color) *image.Paletted {
		p := image.NewPaletted(image.Rect(0, 0, 20, 20), palette.Plan9)
		idx := uint8(p.Palette.Index(c))
		for i := range p.Pix {
			p.Pix[i] = idx
		}
		return p
	}
	var one, two bytes.Buffer
	red, blue := color.RGBA{255, 0, 0, 255}, color.RGBA{0, 0, 255, 255}
	if err := gif.EncodeAll(&one, &gif.GIF{Image: []*image.Paletted{frame(red)}, Delay: []int{0}}); err != nil {
		t.Fatal(err)
	}
	if err := gif.EncodeAll(&two, &gif.GIF{Image: []*image.Paletted{frame(red), frame(blue)}, Delay: []int{10, 10}}); err != nil {
		t.Fatal(err)
	}
	still, fail := Prepare(In{Data: one.Bytes(), Filename: "a.gif"}, false, lim)
	if fail != nil || still.Note != "" || still.ConvertedFrom != "image/gif" || !near(decoded(t, still.File.Data).At(5, 5), 255, 0, 0) {
		t.Errorf("still GIF: %v, note %q", fail, still.Note)
	}
	moving, fail := Prepare(In{Data: two.Bytes(), Filename: "a.gif"}, false, lim)
	if fail != nil || !strings.Contains(moving.Note, "first frame") || !near(decoded(t, moving.File.Data).At(5, 5), 255, 0, 0) {
		t.Errorf("animated GIF: %v, note %q", fail, moving.Note)
	}
	// As a file it goes out whole.
	whole, fail := Prepare(In{Data: two.Bytes(), Filename: "a.gif"}, true, lim)
	if fail != nil || whole.File.Kind != link.FileDocument || whole.File.MimeType != "image/gif" || !bytes.Equal(whole.File.Data, two.Bytes()) {
		t.Errorf("as a file: %v %+v", fail, whole.File.Kind)
	}
}

func TestOtherFilesGoOutAsFiles(t *testing.T) {
	pdf := []byte("%PDF-1.7\n1 0 obj\n<<>>\nendobj\n")
	out, fail := Prepare(In{Data: pdf, Filename: "Rechnung März.pdf", MimeType: "application/pdf"}, false, lim)
	if fail != nil {
		t.Fatal(fail)
	}
	f := out.File
	if f.Kind != link.FileDocument || f.MimeType != "application/pdf" || f.Name != "Rechnung März.pdf" || !bytes.Equal(f.Data, pdf) || f.Thumbnail != nil {
		t.Errorf("%+v", f)
	}
	// The type goes by the bytes: a PDF that came as a picture is a file,
	// and a picture that came as a PDF is a picture.
	lied, _ := Prepare(In{Data: pdf, Filename: "x.jpg", MimeType: "image/jpeg"}, false, lim)
	if lied.File.Kind != link.FileDocument || lied.File.MimeType != "application/pdf" {
		t.Errorf("a PDF named .jpg: %s %s", lied.File.Kind, lied.File.MimeType)
	}
	pic, _ := Prepare(In{Data: jpegOf(t, picture(10, 10, color.NRGBA{1, 2, 3, 255})), Filename: "x.pdf", MimeType: "application/pdf"}, false, lim)
	if pic.File.Kind != link.FilePicture {
		t.Errorf("a JPEG named .pdf: %s", pic.File.Kind)
	}
	// What the bytes do not tell is taken from the type it came with, if
	// that is one.
	for declared, want := range map[string]string{
		"text/calendar":            "text/calendar",
		"Audio/OGG":                "audio/ogg",
		"":                         "application/octet-stream",
		"not a type":               "application/octet-stream",
		"text/html\r\nX-Evil: yes": "application/octet-stream",
	} {
		got, _ := Prepare(In{Data: []byte("BEGIN:VCALENDAR"), Filename: "a.bin", MimeType: declared}, false, lim)
		if got.File.Kind != link.FileDocument || got.File.MimeType != want {
			t.Errorf("declared %q: %s %q", declared, got.File.Kind, got.File.MimeType)
		}
	}
	// A picture that can't be read is not lost: it goes out as a file, and
	// the result says so.
	broken, fail := Prepare(In{Data: append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 40)...), Filename: "b.png"}, false, lim)
	if fail != nil || broken.File.Kind != link.FileDocument || broken.File.MimeType != "image/png" || broken.Note == "" {
		t.Errorf("unreadable picture: %v %+v %q", fail, broken.File.Kind, broken.Note)
	}
}

func TestSizes(t *testing.T) {
	small := Limits{MaxBytes: 1000, MaxDecodeBytes: 48 << 20}
	if _, fail := Prepare(In{Data: nil, Filename: "a"}, false, lim); code(fail) != "file_empty" {
		t.Errorf("empty: %v", fail)
	}
	_, fail := Prepare(In{Data: make([]byte, 1001), Filename: "a.bin"}, false, small)
	if code(fail) != "file_too_large" || !strings.Contains(fail.Message, "Nothing was sent") {
		t.Errorf("too large: %v", fail)
	}
	if _, fail := Prepare(In{Data: make([]byte, 1000), Filename: "a.bin"}, false, small); fail != nil {
		t.Errorf("at the limit: %v", fail)
	}
	// The real limit is said in megabytes.
	_, fail = Prepare(In{Data: make([]byte, 17<<20), Filename: "a.bin"}, false, lim)
	if code(fail) != "file_too_large" || !strings.Contains(fail.Message, "17.0 MB") || !strings.Contains(fail.Message, "at most 16 MB") {
		t.Errorf("17 MB: %v", fail)
	}

	// A picture with more pixels than can be opened here: a PNG is refused
	// with the way out, a JPEG goes out as it is, without a preview.
	tight := Limits{MaxBytes: 16 << 20, MaxDecodeBytes: 100 * 100 * 4}
	big := picture(200, 200, color.NRGBA{9, 9, 9, 255})
	_, fail = Prepare(In{Data: pngOf(t, big), Filename: "big.png"}, false, tight)
	if code(fail) != "picture_too_many_pixels" || !strings.Contains(fail.Message, "as_document") || !strings.Contains(fail.Message, "200 × 200") {
		t.Errorf("large PNG: %v", fail)
	}
	asFile, fail := Prepare(In{Data: pngOf(t, big), Filename: "big.png"}, true, tight)
	if fail != nil || asFile.File.Kind != link.FileDocument || asFile.File.MimeType != "image/png" {
		t.Errorf("large PNG as a file: %v", fail)
	}
	j, fail := Prepare(In{Data: jpegOf(t, big), Filename: "big.jpg"}, false, tight)
	if fail != nil || j.File.Kind != link.FilePicture || j.File.Thumbnail != nil || j.File.Width != 200 {
		t.Errorf("large JPEG: %v %+v", fail, j.File.Kind)
	}
	if ok, fail := Prepare(In{Data: pngOf(t, picture(100, 100, color.NRGBA{9, 9, 9, 255}))}, false, tight); fail != nil || ok.File.Kind != link.FilePicture {
		t.Errorf("at the pixel limit: %v", fail)
	}
	// A picture that only says it is huge costs nothing.
	huge := pngOf(t, picture(1, 1, color.NRGBA{}))
	copy(huge[16:24], []byte{0x7f, 0xff, 0xff, 0xff, 0x7f, 0xff, 0xff, 0xff}) // width and height in the header
	if out, fail := Prepare(In{Data: huge, Filename: "bomb.png"}, false, lim); fail == nil && out.File.Kind == link.FilePicture {
		t.Errorf("a picture of 2^31 pixels a side was opened")
	}
}

func TestNames(t *testing.T) {
	for in, want := range map[string]string{
		"photo.jpg":                       "photo.jpg",
		"":                                "file.png",
		"  ":                              "file.png",
		"../../etc/passwd":                "passwd",
		`C:\Users\me\Bild 1.png`:          "Bild 1.png",
		"a\x00b\nc.png":                   "abc.png",
		`we:ird*na?me"<>|.png`:            "weirdname.png",
		"...":                             "file.png",
		strings.Repeat("x", 300):          strings.Repeat("x", 120),
		strings.Repeat("ä", 200) + ".pdf": strings.Repeat("ä", 116) + ".pdf",
	} {
		if got := safeName(in, "image/png"); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if got := safeName("", "application/zip"); got != "file" {
		t.Errorf("unknown type: %q", got)
	}
}

func TestSniff(t *testing.T) {
	for data, want := range map[string]string{
		"\xff\xd8\xff\xe0":            "image/jpeg",
		"\x89PNG\r\n\x1a\n":           "image/png",
		"GIF89a":                      "image/gif",
		"RIFF\x00\x00\x00\x00WEBPVP8": "image/webp",
		"RIFF\x00\x00\x00\x00WAVEfmt": "application/octet-stream",
		"%PDF-1.4":                    "application/pdf",
		"<svg xmlns=":                 "application/octet-stream",
		"":                            "application/octet-stream",
	} {
		if got := Sniff([]byte(data)); got != want {
			t.Errorf("%q: %s, want %s", data, got, want)
		}
	}
}
