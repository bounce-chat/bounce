package goengine

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/bbrks/go-blurhash"
	"github.com/bounce-chat/bounce/chat"
	go_qr "github.com/piglig/go-qr"
	"github.com/rymdport/go-qrcode"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	maxImageDimension = 16384
	maxImagePixels    = 64 * 1024 * 1024
)

// ErrImageTooLargeToDecode is returned when an untrusted image header exceeds SA2-02 safety limits.
var ErrImageTooLargeToDecode = errors.New("image dimensions exceed safety limit")

var (
	fileReaderMutex sync.Mutex
	fileReaders     = map[uint64]chat.FileReader{}
	fileReaderSeq   atomic.Uint64
)

// RegisterFileReader stores a chat.FileReader under an opaque handle for C# streaming.
func RegisterFileReader(r chat.FileReader) uint64 {
	id := fileReaderSeq.Add(1)
	fileReaderMutex.Lock()
	fileReaders[id] = r
	fileReaderMutex.Unlock()
	return id
}

// ReadFileAt reads from a registered chat.FileReader at the given byte offset.
func ReadFileAt(handle uint64, offset int64, dst []byte) (int, error) {
	if offset < 0 {
		return 0, errors.New("negative read offset")
	}
	fileReaderMutex.Lock()
	r := fileReaders[handle]
	fileReaderMutex.Unlock()
	if r == nil {
		return 0, errors.New("invalid file reader handle")
	}
	return r.ReadAt(dst, offset)
}

// CloseFileReader removes and closes a registered chat.FileReader handle.
func CloseFileReader(handle uint64) {
	fileReaderMutex.Lock()
	r := fileReaders[handle]
	delete(fileReaders, handle)
	fileReaderMutex.Unlock()
	if r != nil {
		_ = r.Close()
	}
}

// CloseAllFileReaders closes every open handle on engine shutdown.
func CloseAllFileReaders() {
	fileReaderMutex.Lock()
	old := fileReaders
	fileReaders = map[uint64]chat.FileReader{}
	fileReaderMutex.Unlock()
	for _, r := range old {
		if r != nil {
			_ = r.Close()
		}
	}
}

// AttachmentInput is sent from C# for each picked file on an outgoing message.
type AttachmentInput struct {
	Path   string `json:"path"`
	Name   string `json:"name"`
	CopyIn bool   `json:"copyIn"`
}

// PrepareOutgoingAttachments opens local file paths, measures embedded images
// safely (SA2-02 + BlurHash), and returns chat.OutgoingAttachment values ready
// for SendDirectMessage / SendGroupMessage.
func PrepareOutgoingAttachments(inputs []AttachmentInput) ([]chat.OutgoingAttachment, error) {
	if len(inputs) == 0 {
		return nil, nil
	}
	prepared := make([]chat.OutgoingAttachment, 0, len(inputs))
	for _, in := range inputs {
		info, err := os.Stat(in.Path)
		if err != nil {
			closeAttachments(prepared)
			return nil, fmt.Errorf("stat attachment %q: %w", in.Path, err)
		}
		if info.Size() == 0 {
			closeAttachments(prepared)
			return nil, chat.ErrFileEmpty
		}
		name := sanitizeAttachmentName(in.Name)
		if name == "" {
			name = sanitizeAttachmentName(filepath.Base(in.Path))
		}
		att := chat.OutgoingAttachment{
			Name:   name,
			Size:   info.Size(),
			CopyIn: in.CopyIn,
		}
		if info.Size() <= chat.EmbeddedFileLimit {
			data, err := os.ReadFile(in.Path)
			if err != nil {
				closeAttachments(prepared)
				return nil, fmt.Errorf("read attachment %q: %w", in.Path, err)
			}
			if imgInfo, err := computeImageInfo(data); err == nil {
				att.Image = imgInfo
			}
			att.Reader = io.NopCloser(bytes.NewReader(data))
		} else {
			f, err := os.Open(in.Path)
			if err != nil {
				closeAttachments(prepared)
				return nil, fmt.Errorf("open attachment %q: %w", in.Path, err)
			}
			att.Reader = f
			att.Source = in.Path
		}
		prepared = append(prepared, att)
	}
	return prepared, nil
}

func closeAttachments(atts []chat.OutgoingAttachment) {
	for _, a := range atts {
		if a.Reader != nil {
			_ = a.Reader.Close()
		}
	}
}

func sanitizeAttachmentName(name string) string {
	name = strings.TrimSpace(name)
	name = strings.ReplaceAll(name, "\\", "/")
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
	}
	if name == "." || name == ".." {
		return ""
	}
	return name
}

// DecodeBoundedImage validates dimensions with image.DecodeConfig before decoding pixels (SA2-02).
func DecodeBoundedImage(data []byte) (image.Image, image.Config, error) {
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

func computeImageInfo(data []byte) (*chat.ImageInfo, error) {
	img, cfg, err := DecodeBoundedImage(data)
	if err != nil {
		return nil, err
	}
	w, h := cfg.Width, cfg.Height
	larger := w
	if h > larger {
		larger = h
	}
	scale := 1
	if larger > 32 {
		scale = larger / 32
	}
	sw, sh := w/scale, h/scale
	if sw < 1 {
		sw = 1
	}
	if sh < 1 {
		sh = 1
	}
	smaller := image.NewRGBA(image.Rect(0, 0, sw, sh))
	draw.NearestNeighbor.Scale(smaller, smaller.Rect, img, img.Bounds(), draw.Over, nil)
	hash, err := blurhash.Encode(4, 4, smaller)
	if err != nil {
		hash = ""
	}
	return &chat.ImageInfo{
		Width:    w,
		Height:   h,
		BlurHash: hash,
	}, nil
}

// DecodeImageBGRA safely decodes PNG/JPEG/GIF/WebP bytes, optionally downscales
// so the longest edge <= maxDim (when maxDim > 0), and returns premultiplied
// BGRA8 pixels directly consumable by WinUI WriteableBitmap alongside decoded
// and original dimensions.
func DecodeImageBGRA(data []byte, maxDim int) (bgra []byte, w int, h int, origW int, origH int, err error) {
	img, cfg, err := DecodeBoundedImage(data)
	if err != nil {
		return nil, 0, 0, 0, 0, err
	}
	origW, origH = cfg.Width, cfg.Height
	dw, dh := origW, origH
	if maxDim > 0 && (dw > maxDim || dh > maxDim) {
		if dw >= dh {
			dw = maxDim
			dh = int(math.Max(1, math.Round(float64(origH)*float64(maxDim)/float64(origW))))
		} else {
			dh = maxDim
			dw = int(math.Max(1, math.Round(float64(origW)*float64(maxDim)/float64(origH))))
		}
	}

	var rgba *image.RGBA
	if dw == origW && dh == origH {
		b := img.Bounds()
		rgba = image.NewRGBA(image.Rect(0, 0, dw, dh))
		draw.Draw(rgba, rgba.Bounds(), img, b.Min, draw.Src)
	} else {
		rgba = image.NewRGBA(image.Rect(0, 0, dw, dh))
		draw.CatmullRom.Scale(rgba, rgba.Bounds(), img, img.Bounds(), draw.Src, nil)
	}

	return rgbaToPremulBGRA(rgba), dw, dh, origW, origH, nil
}

// DecodeBlurHashBGRA decodes a BlurHash string into premultiplied BGRA8 bytes.
func DecodeBlurHashBGRA(hash string, width, height int) ([]byte, int, int, error) {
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
	b := img.Bounds()
	rgba := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(rgba, rgba.Bounds(), img, b.Min, draw.Src)
	return rgbaToPremulBGRA(rgba), b.Dx(), b.Dy(), nil
}

// rgbaToPremulBGRA converts standard Go image.RGBA (already alpha-premultiplied
// in Go's image/color model) into tightly packed BGRA8 for WinUI WriteableBitmap.
func rgbaToPremulBGRA(rgba *image.RGBA) []byte {
	w := rgba.Bounds().Dx()
	h := rgba.Bounds().Dy()
	out := make([]byte, w*h*4)
	for y := 0; y < h; y++ {
		srcRow := y * rgba.Stride
		dstRow := y * w * 4
		for x := 0; x < w; x++ {
			s := srcRow + x*4
			d := dstRow + x*4
			out[d+0] = rgba.Pix[s+2] // B
			out[d+1] = rgba.Pix[s+1] // G
			out[d+2] = rgba.Pix[s+0] // R
			out[d+3] = rgba.Pix[s+3] // A
		}
	}
	return out
}

// DetectImageExt sniffs PNG/JPEG/GIF/WebP magic bytes for Save dialogs when no filename is stored.
func DetectImageExt(data []byte) string {
	switch {
	case len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}):
		return ".png"
	case len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff:
		return ".jpg"
	case len(data) >= 6 && (string(data[:6]) == "GIF87a" || string(data[:6]) == "GIF89a"):
		return ".gif"
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return ".webp"
	default:
		return ".png"
	}
}

// EncodeQRPNG renders text as a crisp QR PNG of size x size pixels.
func EncodeQRPNG(text string, size int) ([]byte, error) {
	if text == "" {
		return nil, errors.New("empty QR payload")
	}
	if size <= 0 {
		size = 256
	}
	return qrcode.Encode(text, qrcode.Medium, size)
}

// DecodeQRBGRA scans a tightly packed BGRA8 camera frame for a QR code.
func DecodeQRBGRA(bgra []byte, width, height int) (string, bool) {
	if width <= 0 || height <= 0 || len(bgra) < width*height*4 {
		return "", false
	}
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		srcRow := y * width * 4
		dstRow := y * img.Stride
		for x := 0; x < width; x++ {
			s := srcRow + x*4
			d := dstRow + x*4
			img.Pix[d+0] = bgra[s+2] // R
			img.Pix[d+1] = bgra[s+1] // G
			img.Pix[d+2] = bgra[s+0] // B
			img.Pix[d+3] = 0xff
		}
	}
	text, err := go_qr.Decode(img)
	if err != nil || strings.TrimSpace(text) == "" {
		return "", false
	}
	return strings.TrimSpace(text), true
}
