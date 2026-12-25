// Package media makes a file from the conversation ready to be sent on
// WhatsApp: it decides whether it goes out as a picture or as a file,
// turns pictures WhatsApp does not show everywhere into JPEG, and makes
// the small preview a picture message carries.  Nothing here talks to a
// network or knows the library.
//
// What a file is goes by its bytes, never by the name or the type it came
// with: both are set by whoever made the file.
package media

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	_ "image/png" // decodes PNG
	"path"
	"strings"
	"unicode"

	_ "golang.org/x/image/webp" // decodes WebP

	"selu-agent-whatsapp/internal/contract"
	"selu-agent-whatsapp/internal/link"
)

// Limits are the sizes a file may have.
type Limits struct {
	// MaxBytes is the largest file that is sent, as a picture or as a file.
	MaxBytes int
	// MaxDecodeBytes bounds the memory a picture may take while it is
	// converted or its preview is made (width × height × bytes a pixel).
	MaxDecodeBytes int
}

// In is a file as the server handed it over.
type In struct {
	Data     []byte
	Filename string
	MimeType string
}

// Out is the file as it will be sent, and what was done to it.
type Out struct {
	File link.File
	// ConvertedFrom is the type a picture had before it was turned into
	// JPEG ("image/png"), or "".
	ConvertedFrom string
	// Note says what the person should know about how it goes out, or "".
	Note string
}

const (
	jpegQuality  = 90
	thumbSide    = 96
	thumbQuality = 60
)

// Megabytes is a size in whole megabytes, for a sentence.
func megabytes(n int) int { return n >> 20 }

// Prepare decides how a file goes out.  A JPEG is sent as it is; PNG, WebP
// and GIF are turned into JPEG; everything else, and every file with
// asDocument, is sent unchanged as a file.
func Prepare(in In, asDocument bool, lim Limits) (Out, *contract.Failure) {
	if len(in.Data) == 0 {
		return Out{}, contract.Fail("file_empty", "The file is empty. Nothing was sent.")
	}
	if len(in.Data) > lim.MaxBytes {
		return Out{}, tooLarge(len(in.Data), lim)
	}
	kind := Sniff(in.Data)
	if asDocument || !strings.HasPrefix(kind, "image/") {
		return document(in, kind), nil
	}

	cfg, _, err := image.DecodeConfig(bytes.NewReader(in.Data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		// It says it is a picture and can't be read as one.
		out := document(in, kind)
		out.Note = "This picture could not be read, so it was sent unchanged as a file."
		return out, nil
	}
	fits := decodeBytes(cfg) <= lim.MaxDecodeBytes
	name := safeName(in.Filename, kind)

	if kind == "image/jpeg" {
		// Sent as it is.  The preview is left out for a picture too large
		// to open here; WhatsApp shows the picture without one.
		out := Out{File: link.File{Kind: link.FilePicture, Data: in.Data, MimeType: kind, Name: name, Width: cfg.Width, Height: cfg.Height}}
		if fits {
			if img, _, err := image.Decode(bytes.NewReader(in.Data)); err == nil {
				out.File.Thumbnail = thumbnail(img)
			}
		}
		return out, nil
	}

	if !fits {
		return Out{}, contract.Fail("picture_too_many_pixels",
			"This picture is %d × %d pixels, too large to be turned into the JPEG WhatsApp shows. Nothing was sent. It can go out unchanged as a file: call again with as_document true.", cfg.Width, cfg.Height)
	}
	var img image.Image
	note := ""
	if kind == "image/gif" {
		all, err := gif.DecodeAll(bytes.NewReader(in.Data))
		if err != nil || len(all.Image) == 0 {
			out := document(in, kind)
			out.Note = "This picture could not be read, so it was sent unchanged as a file."
			return out, nil
		}
		if len(all.Image) > 1 {
			note = "The picture is animated; only its first frame was sent. Call with as_document true to send the animation itself as a file."
		}
		img = all.Image[0]
	} else {
		img, _, err = image.Decode(bytes.NewReader(in.Data))
		if err != nil {
			out := document(in, kind)
			out.Note = "This picture could not be read, so it was sent unchanged as a file."
			return out, nil
		}
	}
	flat := onWhite(img)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, flat, &jpeg.Options{Quality: jpegQuality}); err != nil {
		return Out{}, contract.Fail("picture_unreadable", "This picture could not be turned into a JPEG. Nothing was sent. It can go out unchanged as a file: call again with as_document true.")
	}
	if buf.Len() > lim.MaxBytes {
		return Out{}, tooLarge(buf.Len(), lim)
	}
	b := img.Bounds()
	return Out{
		File: link.File{Kind: link.FilePicture, Data: buf.Bytes(), MimeType: "image/jpeg",
			Name: swapExt(name, ".jpg"), Width: b.Dx(), Height: b.Dy(), Thumbnail: thumbnail(flat)},
		ConvertedFrom: kind,
		Note:          note,
	}, nil
}

func tooLarge(size int, lim Limits) *contract.Failure {
	return contract.Fail("file_too_large", "The file is %.1f MB; this skill sends at most %d MB on WhatsApp. Nothing was sent.",
		float64(size)/(1<<20), megabytes(lim.MaxBytes))
}

func document(in In, sniffed string) Out {
	mime := sniffed
	if mime == "" || mime == "application/octet-stream" {
		// Nothing told by the bytes: the type the file came with, if it is
		// one.
		mime = "application/octet-stream"
		if declared := strings.ToLower(strings.TrimSpace(in.MimeType)); validMime(declared) {
			mime = declared
		}
	}
	return Out{File: link.File{Kind: link.FileDocument, Data: in.Data, MimeType: mime, Name: safeName(in.Filename, mime)}}
}

func validMime(s string) bool {
	main, sub, ok := strings.Cut(s, "/")
	if !ok || main == "" || sub == "" || len(s) > 100 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || strings.ContainsRune("/.+-", r)) {
			return false
		}
	}
	return true
}

// Sniff tells the type of a file from its first bytes: the picture types
// this package handles, PDF, and otherwise "application/octet-stream".
func Sniff(data []byte) string {
	has := func(at int, magic string) bool {
		return len(data) >= at+len(magic) && string(data[at:at+len(magic)]) == magic
	}
	switch {
	case has(0, "\xff\xd8\xff"):
		return "image/jpeg"
	case has(0, "\x89PNG\r\n\x1a\n"):
		return "image/png"
	case has(0, "GIF87a"), has(0, "GIF89a"):
		return "image/gif"
	case has(0, "RIFF") && has(8, "WEBP"):
		return "image/webp"
	case has(0, "%PDF-"):
		return "application/pdf"
	}
	return "application/octet-stream"
}

// decodeBytes is about what a picture takes in memory once it is open.
func decodeBytes(cfg image.Config) int {
	per := 4
	switch cfg.ColorModel {
	case color.RGBA64Model, color.NRGBA64Model:
		per = 8
	case color.Gray16Model:
		per = 2
	case color.GrayModel:
		per = 1
	case color.YCbCrModel, color.CMYKModel:
		per = 4 // at most; JPEG keeps less
	}
	const max = int(^uint(0) >> 1)
	if cfg.Width > 0 && cfg.Height > max/per/cfg.Width {
		return max
	}
	return cfg.Width * cfg.Height * per
}

// white shows a picture on a white ground: JPEG has no transparency, and
// what is see-through would come out black.
type white struct{ image.Image }

func (w white) ColorModel() color.Model { return color.RGBAModel }

func (w white) At(x, y int) color.Color {
	r, g, b, a := w.Image.At(x, y).RGBA() // alpha-premultiplied, 16 bit
	if a == 0xffff {
		return color.RGBA{uint8(r >> 8), uint8(g >> 8), uint8(b >> 8), 0xff}
	}
	rest := 0xffff - a
	return color.RGBA{uint8((r + rest) >> 8), uint8((g + rest) >> 8), uint8((b + rest) >> 8), 0xff}
}

func onWhite(img image.Image) image.Image {
	if o, ok := img.(interface{ Opaque() bool }); ok && o.Opaque() {
		return img
	}
	return white{img}
}

// thumbnail is the small preview a picture message carries, as JPEG.
func thumbnail(img image.Image) []byte {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}
	tw, th := thumbSide, thumbSide
	if w >= h {
		th = max(1, h*thumbSide/w)
	} else {
		tw = max(1, w*thumbSide/h)
	}
	if w < tw || h < th {
		tw, th = w, h
	}
	out := image.NewRGBA(image.Rect(0, 0, tw, th))
	const grid = 3 // samples a side for each pixel of the preview
	for y := 0; y < th; y++ {
		for x := 0; x < tw; x++ {
			var r, g, bl, n uint32
			for sy := 0; sy < grid; sy++ {
				for sx := 0; sx < grid; sx++ {
					px := b.Min.X + (x*grid+sx)*w/(tw*grid)
					py := b.Min.Y + (y*grid+sy)*h/(th*grid)
					cr, cg, cb, _ := img.At(px, py).RGBA()
					r, g, bl, n = r+cr, g+cg, bl+cb, n+1
				}
			}
			out.SetRGBA(x, y, color.RGBA{uint8(r / n >> 8), uint8(g / n >> 8), uint8(bl / n >> 8), 0xff})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: thumbQuality}); err != nil {
		return nil
	}
	return buf.Bytes()
}

var extensions = map[string]string{
	"image/jpeg":      ".jpg",
	"image/png":       ".png",
	"image/gif":       ".gif",
	"image/webp":      ".webp",
	"application/pdf": ".pdf",
}

// safeName is the name a file is sent under: the last part of the name it
// came with, without anything that is not a plain character, and never
// empty.
func safeName(name, mime string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	name = path.Base(strings.TrimSpace(name))
	var b strings.Builder
	for _, r := range name {
		if unicode.IsControl(r) || strings.ContainsRune(`/:*?"<>|`, r) {
			continue
		}
		b.WriteRune(r)
	}
	name = strings.TrimSpace(strings.Trim(b.String(), "."))
	if r := []rune(name); len(r) > 120 {
		ext := path.Ext(name)
		if len([]rune(ext)) > 10 {
			ext = ""
		}
		name = string(r[:120-len([]rune(ext))]) + ext
	}
	if name == "" {
		name = "file" + extensions[mime]
	}
	return name
}

func swapExt(name, ext string) string {
	return strings.TrimSuffix(name, path.Ext(name)) + ext
}
