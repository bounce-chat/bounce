package goengine

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/bounce-chat/bounce/chat"
)

func TestErrorCodeFor(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{nil, ""},
		{chat.ErrPasswordRequired, string(chat.ErrorPasswordRequired)},
		{chat.ErrWrongPassword, string(chat.ErrorWrongPassword)},
		{chat.ErrKeystoreSecretMissing, string(chat.ErrorKeystoreSecretMissing)},
		{chat.ErrKeystoreUnavailable, string(chat.ErrorKeystoreUnavailable)},
		{chat.ErrKeyFileMissing, "KeyFileMissing"},
		{chat.ErrKeyFileDamaged, "KeyFileDamaged"},
		{chat.ErrWrongRecoveryCode, "WrongRecoveryCode"},
		{chat.ErrMistypedRecoveryCode, "MistypedRecoveryCode"},
		{chat.ErrNoRecoveryCode, "NoRecoveryCode"},
		{chat.ErrInstallUnwrapped, string(chat.ErrorInstallUnwrapped)},
		{chat.ErrRollUnfinished, string(chat.ErrorRollUnfinished)},
		{chat.ErrSyncRequestCancelled, string(chat.ErrorSyncRequestCancelled)},
		{chat.ErrFileTooBig, string(chat.ErrorFileTooBig)},
		{chat.ErrFileEmpty, string(chat.ErrorFileEmpty)},
		{errors.New("other"), ""},
	}
	for _, tc := range cases {
		if got := ErrorCodeFor(tc.err); got != tc.want {
			t.Errorf("ErrorCodeFor(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}

func TestDecodeImageBGRAAndDownscale(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 100, 50))
	for y := 0; y < 50; y++ {
		for x := 0; x < 100; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 0x10, G: 0x80, B: 0xF0, A: 0xFF})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png encode: %v", err)
	}

	bgra, w, h, ow, oh, err := DecodeImageBGRA(buf.Bytes(), 40)
	if err != nil {
		t.Fatalf("DecodeImageBGRA: %v", err)
	}
	if ow != 100 || oh != 50 {
		t.Fatalf("orig = %dx%d, want 100x50", ow, oh)
	}
	if w != 40 || h != 20 {
		t.Fatalf("scaled = %dx%d, want 40x20", w, h)
	}
	if len(bgra) != w*h*4 {
		t.Fatalf("len(bgra) = %d, want %d", len(bgra), w*h*4)
	}
	// Check BGRA channel order at center pixel.
	idx := (10*w + 20) * 4
	if bgra[idx+0] != 0xF0 || bgra[idx+1] != 0x80 || bgra[idx+2] != 0x10 || bgra[idx+3] != 0xFF {
		t.Fatalf("pixel BGRA = %v, want [240 128 16 255]", bgra[idx:idx+4])
	}
}

func TestDecodeBoundedImageRejectsDimensionBomb(t *testing.T) {
	// Synthesize a minimal PNG header claiming 20000x20000 dimensions (SA2-02).
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a})
	// IHDR length = 13
	_ = binary.Write(&buf, binary.BigEndian, uint32(13))
	var ihdr bytes.Buffer
	ihdr.WriteString("IHDR")
	_ = binary.Write(&ihdr, binary.BigEndian, uint32(20000))
	_ = binary.Write(&ihdr, binary.BigEndian, uint32(20000))
	ihdr.Write([]byte{8, 6, 0, 0, 0}) // 8-bit RGBA
	buf.Write(ihdr.Bytes())
	_ = binary.Write(&buf, binary.BigEndian, crc32.ChecksumIEEE(ihdr.Bytes()))

	if _, _, err := DecodeBoundedImage(buf.Bytes()); !errors.Is(err, ErrImageTooLargeToDecode) {
		t.Fatalf("expected ErrImageTooLargeToDecode, got %v", err)
	}
}

func TestDetectImageExt(t *testing.T) {
	if got := DetectImageExt([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}); got != ".png" {
		t.Fatalf("png ext = %q", got)
	}
	if got := DetectImageExt([]byte{0xff, 0xd8, 0xff, 0xe0}); got != ".jpg" {
		t.Fatalf("jpg ext = %q", got)
	}
	if got := DetectImageExt([]byte("GIF89a...")); got != ".gif" {
		t.Fatalf("gif ext = %q", got)
	}
	if got := DetectImageExt([]byte("RIFF\x00\x00\x00\x00WEBP")); got != ".webp" {
		t.Fatalf("webp ext = %q", got)
	}
}

func TestQREncodeAndDecodeRoundtrip(t *testing.T) {
	const payload = "tor://exampleonionaddress1234567890:secret"
	pngBytes, err := EncodeQRPNG(payload, 256)
	if err != nil {
		t.Fatalf("EncodeQRPNG: %v", err)
	}
	bgra, w, h, _, _, err := DecodeImageBGRA(pngBytes, 0)
	if err != nil {
		t.Fatalf("DecodeImageBGRA(qr): %v", err)
	}
	decoded, ok := DecodeQRBGRA(bgra, w, h)
	if !ok || decoded != payload {
		t.Fatalf("DecodeQRBGRA = (%q, %v), want (%q, true)", decoded, ok, payload)
	}
}

func TestBlurHashDecode(t *testing.T) {
	bgra, w, h, err := DecodeBlurHashBGRA("LEHV6nWB2yk8pyo0adR*.7kCMdnj", 32, 24)
	if err != nil {
		t.Fatalf("DecodeBlurHashBGRA: %v", err)
	}
	if w != 32 || h != 24 || len(bgra) != 32*24*4 {
		t.Fatalf("unexpected blurhash output: %dx%d len=%d", w, h, len(bgra))
	}
}

type memFileReader struct {
	data   []byte
	closed bool
}

func (m *memFileReader) ReadAt(p []byte, off int64) (int, error) {
	if off >= int64(len(m.data)) {
		return 0, io.EOF
	}
	n := copy(p, m.data[off:])
	if off+int64(n) >= int64(len(m.data)) {
		return n, io.EOF
	}
	return n, nil
}

func (m *memFileReader) Size() int64  { return int64(len(m.data)) }
func (m *memFileReader) Close() error { m.closed = true; return nil }

func TestFileReaderHandles(t *testing.T) {
	r := &memFileReader{data: []byte("hello encrypted blob")}
	h := RegisterFileReader(r)
	buf := make([]byte, 9)
	n, err := ReadFileAt(h, 6, buf)
	if err != nil && err != io.EOF {
		t.Fatalf("ReadFileAt: %v", err)
	}
	if string(buf[:n]) != "encrypted" {
		t.Fatalf("ReadFileAt = %q, want %q", string(buf[:n]), "encrypted")
	}
	CloseFileReader(h)
	if !r.closed {
		t.Fatal("expected reader to be closed")
	}
	if _, err := ReadFileAt(h, 0, buf); err == nil {
		t.Fatal("expected error reading closed handle")
	}
}

func TestPrepareOutgoingAttachments(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "sample.png")
	img := image.NewRGBA(image.Rect(0, 0, 16, 12))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png encode: %v", err)
	}
	if err := os.WriteFile(imgPath, buf.Bytes(), 0600); err != nil {
		t.Fatalf("write png: %v", err)
	}

	emptyPath := filepath.Join(dir, "empty.bin")
	if err := os.WriteFile(emptyPath, nil, 0600); err != nil {
		t.Fatalf("write empty: %v", err)
	}

	atts, err := PrepareOutgoingAttachments([]AttachmentInput{{Path: imgPath, Name: "../sample.png"}})
	if err != nil {
		t.Fatalf("PrepareOutgoingAttachments: %v", err)
	}
	defer closeAttachments(atts)
	if len(atts) != 1 || atts[0].Name != "sample.png" {
		t.Fatalf("unexpected attachment name: %+v", atts)
	}
	if atts[0].Image == nil || atts[0].Image.Width != 16 || atts[0].Image.Height != 12 || atts[0].Image.BlurHash == "" {
		t.Fatalf("expected ImageInfo with BlurHash, got %+v", atts[0].Image)
	}

	if _, err := PrepareOutgoingAttachments([]AttachmentInput{{Path: emptyPath}}); !errors.Is(err, chat.ErrFileEmpty) {
		t.Fatalf("expected ErrFileEmpty, got %v", err)
	}
}
