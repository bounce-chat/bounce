package gtk

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/bbrks/go-blurhash"
	"github.com/bounce-chat/bounce/chat"
	go_qr "github.com/piglig/go-qr"
	"github.com/rymdport/go-qrcode"
	_ "golang.org/x/image/webp"
)

const (
	maxImageDimension = 16384
	maxImagePixels    = 64 * 1024 * 1024
)

type videoReaderEntry struct {
	reader chat.FileReader
	sr     *io.SectionReader
}

var (
	ErrImageTooLargeToDecode = errors.New("image dimensions exceed safety limit")

	videoReaderMutex sync.Mutex
	videoReaders     = map[uint64]*videoReaderEntry{}
	videoReaderSeq   atomic.Uint64

	videoThumbMutex sync.Mutex
	videoThumbCache = map[chat.ID]videoThumbEntry{}
	videoThumbSem   = make(chan struct{}, 2)
)

type videoThumbEntry struct {
	jpeg    []byte
	w, h    int
	pending bool
	failed  bool
}

func clearVideoThumbCache() {
	videoThumbMutex.Lock()
	videoThumbCache = map[chat.ID]videoThumbEntry{}
	videoThumbMutex.Unlock()
}

func invalidateFailedVideoThumb(id chat.ID) {
	videoThumbMutex.Lock()
	if e, ok := videoThumbCache[id]; ok && e.failed {
		delete(videoThumbCache, id)
	}
	videoThumbMutex.Unlock()
}

// encodeVideoThumbJPEG downscales a tightly packed RGBA frame so its longest edge
// fits within maxDim (preserving aspect ratio) and encodes it as JPEG bytes.
func encodeVideoThumbJPEG(rgba []byte, sw, sh, maxDim int) ([]byte, int, int, error) {
	if sw <= 0 || sh <= 0 || len(rgba) < sw*sh*4 {
		return nil, 0, 0, errors.New("invalid video frame buffer")
	}
	dw, dh := sw, sh
	if maxDim > 0 && (sw > maxDim || sh > maxDim) {
		if sw >= sh {
			dw = maxDim
			dh = int(math.Max(1, math.Round(float64(sh)*float64(maxDim)/float64(sw))))
		} else {
			dh = maxDim
			dw = int(math.Max(1, math.Round(float64(sw)*float64(maxDim)/float64(sh))))
		}
	}

	var img *image.RGBA
	if dw == sw && dh == sh {
		img = &image.RGBA{
			Pix:    rgba,
			Stride: sw * 4,
			Rect:   image.Rect(0, 0, sw, sh),
		}
	} else {
		img = image.NewRGBA(image.Rect(0, 0, dw, dh))
		scaleX := float64(sw) / float64(dw)
		scaleY := float64(sh) / float64(dh)
		for y := 0; y < dh; y++ {
			fy := (float64(y)+0.5)*scaleY - 0.5
			if fy < 0 {
				fy = 0
			}
			y0 := int(fy)
			y1 := y0 + 1
			if y1 >= sh {
				y1 = sh - 1
			}
			wy := fy - float64(y0)
			if wy < 0 {
				wy = 0
			}
			dstRow := y * img.Stride
			row0 := y0 * sw * 4
			row1 := y1 * sw * 4
			for x := 0; x < dw; x++ {
				fx := (float64(x)+0.5)*scaleX - 0.5
				if fx < 0 {
					fx = 0
				}
				x0 := int(fx)
				x1 := x0 + 1
				if x1 >= sw {
					x1 = sw - 1
				}
				wx := fx - float64(x0)
				if wx < 0 {
					wx = 0
				}
				p00 := row0 + x0*4
				p10 := row0 + x1*4
				p01 := row1 + x0*4
				p11 := row1 + x1*4
				for ch := 0; ch < 3; ch++ {
					top := float64(rgba[p00+ch])*(1-wx) + float64(rgba[p10+ch])*wx
					bot := float64(rgba[p01+ch])*(1-wx) + float64(rgba[p11+ch])*wx
					val := top*(1-wy) + bot*wy + 0.5
					if val < 0 {
						val = 0
					} else if val > 255 {
						val = 255
					}
					img.Pix[dstRow+x*4+ch] = uint8(val)
				}
				img.Pix[dstRow+x*4+3] = 0xff
			}
		}
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		return nil, 0, 0, err
	}
	return buf.Bytes(), dw, dh, nil
}

// registerVideoReader registers a chat.FileReader under an opaque uint64 handle for BounceBlobStream.
func registerVideoReader(r chat.FileReader) uint64 {
	id := videoReaderSeq.Add(1)
	videoReaderMutex.Lock()
	videoReaders[id] = &videoReaderEntry{
		reader: r,
		sr:     io.NewSectionReader(r, 0, r.Size()),
	}
	videoReaderMutex.Unlock()
	return id
}

func getVideoReader(id uint64) *videoReaderEntry {
	videoReaderMutex.Lock()
	e := videoReaders[id]
	videoReaderMutex.Unlock()
	return e
}

func closeVideoReader(id uint64) {
	videoReaderMutex.Lock()
	e := videoReaders[id]
	delete(videoReaders, id)
	videoReaderMutex.Unlock()
	if e != nil && e.reader != nil {
		_ = e.reader.Close()
	}
}

// decodeBoundedImage validates dimensions with image.DecodeConfig before decoding pixels (SA2-02).
func decodeBoundedImage(data []byte) (image.Image, image.Config, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, image.Config{}, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 ||
		cfg.Width > maxImageDimension || cfg.Height > maxImageDimension ||
		int64(cfg.Width)*int64(cfg.Height) > maxImagePixels {
		return nil, cfg, ErrImageTooLargeToDecode
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, cfg, err
	}
	return img, cfg, nil
}

// decodeBlurHashRGBA decodes a BlurHash string into tightly packed 8-bit RGBA bytes.
func decodeBlurHashRGBA(hash string, width, height int) ([]byte, int, int, error) {
	if hash == "" {
		return nil, 0, 0, errors.New("empty blurhash")
	}
	if width <= 0 {
		width = 32
	}
	if height <= 0 {
		height = 32
	}
	if width > 64 {
		height = int(math.Max(1, math.Round(float64(height)*64.0/float64(width))))
		width = 64
	}
	if height > 64 {
		width = int(math.Max(1, math.Round(float64(width)*64.0/float64(height))))
		height = 64
	}
	img, err := blurhash.Decode(hash, width, height, 1)
	if err != nil {
		return nil, 0, 0, err
	}
	rgba := imageToRGBA(img)
	return rgba.Pix, rgba.Bounds().Dx(), rgba.Bounds().Dy(), nil
}

func imageToRGBA(img image.Image) *image.RGBA {
	if rgba, ok := img.(*image.RGBA); ok && rgba.Stride == rgba.Bounds().Dx()*4 {
		return rgba
	}
	b := img.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), img, b.Min, draw.Src)
	return dst
}

// computeImageInfo decodes an image file safely and builds chat.ImageInfo with BlurHash.
func computeImageInfo(data []byte) (*chat.ImageInfo, error) {
	img, cfg, err := decodeBoundedImage(data)
	if err != nil {
		return nil, err
	}
	hash, err := blurhash.Encode(4, 3, img)
	if err != nil {
		hash = ""
	}
	return &chat.ImageInfo{
		Width:    cfg.Width,
		Height:   cfg.Height,
		BlurHash: hash,
	}, nil
}

// prepareOutgoingAttachment inspects a local file path and builds a chat.OutgoingAttachment.
func prepareOutgoingAttachment(filePath string, treatAsImage bool) (chat.OutgoingAttachment, error) {
	info, err := os.Stat(filePath)
	if err != nil {
		return chat.OutgoingAttachment{}, err
	}
	if info.Size() == 0 {
		return chat.OutgoingAttachment{}, chat.ErrFileEmpty
	}
	att := chat.OutgoingAttachment{
		Name:   sanitizeFilename(filepath.Base(filePath)),
		Size:   info.Size(),
		Source: filePath,
	}
	if info.Size() <= chat.EmbeddedFileLimit {
		data, err := os.ReadFile(filePath)
		if err != nil {
			return chat.OutgoingAttachment{}, err
		}
		if treatAsImage || looksLikeImagePath(filePath) {
			imgInfo, err := computeImageInfo(data)
			if err == nil {
				att.Image = imgInfo
			} else if treatAsImage {
				return chat.OutgoingAttachment{}, err
			}
		}
		att.Reader = io.NopCloser(bytes.NewReader(data))
		att.Source = ""
	} else if treatAsImage {
		return chat.OutgoingAttachment{}, chat.ErrFileTooBig
	}
	return att, nil
}

func looksLikeImagePath(p string) bool {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return true
	default:
		return false
	}
}

// avatarColorRGB derives the deterministic per-ID HSV color matching Fyne's
// idToColor (ui/fyneui/default_image.go) and Android's uuidColor so avatars
// and group sender names share the exact same color across every client.
func avatarColorRGB(id chat.ID) (uint8, uint8, uint8) {
	h := float64(binary.BigEndian.Uint16(id[0:2]) % 360)
	s := float64(id[3]%10+65) / 100.0
	const v = 0.8

	c := v * s
	x := c * (1 - math.Abs(math.Mod(h/60.0, 2)-1))
	m := v - c

	var rPrime, gPrime, bPrime float64
	switch {
	case h < 60:
		rPrime, gPrime = c, x
	case h < 120:
		rPrime, gPrime = x, c
	case h < 180:
		gPrime, bPrime = c, x
	case h < 240:
		gPrime, bPrime = x, c
	case h < 300:
		rPrime, bPrime = x, c
	default:
		rPrime, bPrime = c, x
	}

	return uint8((rPrime + m) * 255), uint8((gPrime + m) * 255), uint8((bPrime + m) * 255)
}

func avatarInitial(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "?"
	}
	r, _ := utf8.DecodeRuneInString(trimmed)
	if r == utf8.RuneError {
		return "?"
	}
	return strings.ToUpper(string(r))
}

// encodeQRPNG renders text as a crisp 256x256 QR PNG for My Code / Link a Device tabs.
func encodeQRPNG(text string) ([]byte, error) {
	if text == "" {
		return nil, errors.New("empty QR payload")
	}
	return qrcode.Encode(text, qrcode.Medium, 256)
}

// decodeQRFromRGB scans an RGB24 camera frame for a QR code using go-qr.
func decodeQRFromRGB(rgb []byte, width, height int) (string, bool) {
	if width <= 0 || height <= 0 || len(rgb) < width*height*3 {
		return "", false
	}
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	srcIdx := 0
	for y := 0; y < height; y++ {
		dstRow := y * img.Stride
		for x := 0; x < width; x++ {
			img.Pix[dstRow+x*4+0] = rgb[srcIdx+0]
			img.Pix[dstRow+x*4+1] = rgb[srcIdx+1]
			img.Pix[dstRow+x*4+2] = rgb[srcIdx+2]
			img.Pix[dstRow+x*4+3] = 0xff
			srcIdx += 3
		}
	}
	text, err := go_qr.Decode(img)
	if err != nil || strings.TrimSpace(text) == "" {
		return "", false
	}
	return strings.TrimSpace(text), true
}

// renderCircularAvatarPNG crops and masks raw image bytes to a circular PNG for OS notifications.
func renderCircularAvatarPNG(data []byte, size int) ([]byte, error) {
	if size <= 0 {
		size = 96
	}
	src, _, err := decodeBoundedImage(data)
	if err != nil {
		return nil, err
	}
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	side := sw
	if sh < side {
		side = sh
	}
	ox := sb.Min.X + (sw-side)/2
	oy := sb.Min.Y + (sh-side)/2

	dst := image.NewRGBA(image.Rect(0, 0, size, size))
	center := float64(size) / 2.0
	r2 := center * center
	for y := 0; y < size; y++ {
		dy := float64(y) + 0.5 - center
		sy := oy + (y*side)/size
		for x := 0; x < size; x++ {
			dx := float64(x) + 0.5 - center
			if dx*dx+dy*dy > r2 {
				continue
			}
			sx := ox + (x*side)/size
			dst.Set(x, y, color.RGBAModel.Convert(src.At(sx, sy)))
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, dst); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
