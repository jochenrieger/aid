package artifacts

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type previewFixtureMember struct {
	path         string
	relativePath string
	fileType     string
	dev          uint64
	ino          uint64
	size         int64
	mtimeNS      int64
}

func statPreviewMember(t *testing.T, fullPath, relativePath, fileType string) previewFixtureMember {
	t.Helper()
	info, err := os.Lstat(fullPath)
	if err != nil {
		t.Fatal(err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("missing Stat_t")
	}
	return previewFixtureMember{
		path:         fullPath,
		relativePath: relativePath,
		fileType:     fileType,
		dev:          uint64(st.Dev),
		ino:          st.Ino,
		size:         info.Size(),
		mtimeNS:      info.ModTime().UnixNano(),
	}
}

func writeTestRootsConfig(t *testing.T, dir string, roots ...object) string {
	t.Helper()
	cfgPath := filepath.Join(dir, "roots.json")
	payload := object{
		"schema": rootsConfigSchema,
		"roots":  roots,
		"limits": object{"max_files": 10000, "max_seconds": 30},
	}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(dir, fmt.Sprintf("roots-%d.tmp", time.Now().UnixNano()))
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, cfgPath); err != nil {
		t.Fatal(err)
	}
	return cfgPath
}

func writeCustomInventory(t *testing.T, stateDir string, bundles []object) {
	t.Helper()
	const date = "2026-11-22T10:00:00Z"
	totalFiles := 0
	var totalBytes int64
	protectedCount := 0
	for _, b := range bundles {
		files := len(b["members"].([]any))
		b["files"] = files
		totalFiles += files
		if bytesVal, ok := b["bytes"].(int64); ok {
			totalBytes += bytesVal
		}
		if prot, ok := b["protected"].(bool); ok && prot {
			protectedCount++
		}
	}
	inv := object{
		"schema":    InventorySchema,
		"state_dir": stateDir,
		"scan": object{
			"started_at":       date,
			"completed_at":     date,
			"duration_seconds": 0.1,
			"complete":         true,
			"roots":            []any{},
			"warnings":         []string{},
		},
		"totals": object{
			"files":             totalFiles,
			"bytes":             totalBytes,
			"bundles":           len(bundles),
			"protected_bundles": protectedCount,
		},
		"bundles": bundles,
	}
	data, err := json.Marshal(inv)
	if err != nil {
		t.Fatal(err)
	}
	temp := filepath.Join(stateDir, fmt.Sprintf("inventory-%d.tmp", time.Now().UnixNano()))
	if err := os.WriteFile(temp, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(temp, filepath.Join(stateDir, "inventory.json")); err != nil {
		t.Fatal(err)
	}
}

func makeBundleObject(id, bundlePath string, protected bool, members []previewFixtureMember) object {
	return makeBundleObjectWithKind(id, bundlePath, "directory", protected, members)
}

func makeBundleObjectWithKind(id, bundlePath, kind string, protected bool, members []previewFixtureMember) object {
	memberRows := make([]any, 0, len(members))
	var totalBytes int64
	types := object{}
	for _, m := range members {
		memberRows = append(memberRows, object{
			"path":          m.path,
			"relative_path": m.relativePath,
			"type":          m.fileType,
			"dev":           m.dev,
			"ino":           m.ino,
			"size":          m.size,
			"mtime_ns":      m.mtimeNS,
		})
		totalBytes += m.size
		if prev, ok := types[m.fileType].(int); ok {
			types[m.fileType] = prev + 1
		} else {
			types[m.fileType] = 1
		}
	}
	reviewState := "new"
	if protected {
		kind = "protected"
		reviewState = "protected"
	}
	return object{
		"id":                 id,
		"path":               bundlePath,
		"project":            filepath.Dir(bundlePath),
		"kind":               kind,
		"files":              len(members),
		"bytes":              totalBytes,
		"newest_mtime":       "2026-11-22T10:00:00Z",
		"types":              types,
		"git":                object{"tracked": 0, "ignored": len(members), "untracked": 0, "not_repo": 0, "unknown": 0},
		"protected":          protected,
		"protection_reasons": []string{},
		"complete":           true,
		"metadata_digest":    strings.Repeat("a", 64),
		"members":            memberRows,
		"assessment":         nil,
		"decision":           nil,
		"review_state":       reviewState,
	}
}

func makePNGBytes(t *testing.T, w, h int, noisy bool, textChunk string) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	rng := rand.New(rand.NewPCG(42, 99))
	for y := range h {
		for x := range w {
			if noisy {
				img.SetNRGBA(x, y, color.NRGBA{
					R: uint8(rng.Uint32()),
					G: uint8(rng.Uint32()),
					B: uint8(rng.Uint32()),
					A: 255,
				})
			} else {
				img.SetNRGBA(x, y, color.NRGBA{
					R: uint8((x * 255) / max(1, w)),
					G: uint8((y * 255) / max(1, h)),
					B: 120,
					A: 255,
				})
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	if textChunk == "" {
		return raw
	}
	// Inject a valid PNG tEXt chunk right before IEND to verify metadata stripping.
	iendPos := len(raw) - 12
	payload := append([]byte("Comment\x00"), []byte(textChunk)...)
	var chunk bytes.Buffer
	_ = binary.Write(&chunk, binary.BigEndian, uint32(len(payload)))
	chunk.WriteString("tEXt")
	chunk.Write(payload)
	crc := crc32.ChecksumIEEE(append([]byte("tEXt"), payload...))
	_ = binary.Write(&chunk, binary.BigEndian, crc)
	out := make([]byte, 0, len(raw)+chunk.Len())
	out = append(out, raw[:iendPos]...)
	out = append(out, chunk.Bytes()...)
	out = append(out, raw[iendPos:]...)
	return out
}

func makeJPEGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 80, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeGIFBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	palette := color.Palette{color.RGBA{R: 10, G: 20, B: 30, A: 255}, color.RGBA{R: 200, G: 180, B: 40, A: 255}}
	img := image.NewPaletted(image.Rect(0, 0, w, h), palette)
	for y := range h {
		for x := range w {
			img.SetColorIndex(x, y, uint8((x+y)%2))
		}
	}
	var buf bytes.Buffer
	if err := gif.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// makeValidVP8LWebP encodes a genuine RFC 9649 lossless VP8L WebP image using
// simple 2-symbol Huffman prefix codes (3 bits per pixel).
func makeValidVP8LWebP(w, h int) []byte {
	var bits []byte
	var cur byte
	var nbits uint
	put := func(val uint32, count uint) {
		for i := range count {
			if (val>>i)&1 != 0 {
				cur |= 1 << nbits
			}
			nbits++
			if nbits == 8 {
				bits = append(bits, cur)
				cur = 0
				nbits = 0
			}
		}
	}
	put(0, 1) // no transform
	put(0, 1) // no color cache
	put(0, 1) // no meta prefix codes
	// Green, Red, Blue trees: 2 symbols (0, 255).
	for range 3 {
		put(1, 1) // simple code
		put(1, 1) // 2 symbols
		put(1, 1) // first symbol 8 bits
		put(0, 8)
		put(255, 8)
	}
	// Alpha tree: 1 symbol (255).
	put(1, 1)
	put(0, 1)
	put(1, 1)
	put(255, 8)
	// Distance tree: 1 symbol (0).
	put(1, 1)
	put(0, 1)
	put(0, 1)
	put(0, 1)
	totalPixels := w * h
	for i := range totalPixels {
		put(uint32(i&1), 1)
		put(uint32((i>>1)&1), 1)
		put(uint32((i>>2)&1), 1)
	}
	if nbits > 0 {
		bits = append(bits, cur)
	}

	payload := make([]byte, 5+len(bits))
	payload[0] = 0x2f
	hdr := uint32(w-1) | (uint32(h-1) << 14)
	binary.LittleEndian.PutUint32(payload[1:5], hdr)
	copy(payload[5:], bits)
	return wrapWebPChunks(struct {
		fourCC  string
		payload []byte
	}{"VP8L", payload})
}

func wrapWebPChunks(chunks ...struct {
	fourCC  string
	payload []byte
}) []byte {
	var body bytes.Buffer
	body.WriteString("WEBP")
	for _, c := range chunks {
		body.WriteString(c.fourCC)
		_ = binary.Write(&body, binary.LittleEndian, uint32(len(c.payload)))
		body.Write(c.payload)
		if len(c.payload)%2 == 1 {
			body.WriteByte(0)
		}
	}
	out := make([]byte, 8+body.Len())
	copy(out[0:4], "RIFF")
	binary.LittleEndian.PutUint32(out[4:8], uint32(body.Len()))
	copy(out[8:], body.Bytes())
	return out
}

// real1x1VP8LossyWebP is a valid 1x1 lossy VP8 WebP generated by cwebp.
var real1x1VP8LossyWebP = []byte{
	0x52, 0x49, 0x46, 0x46, 0x3c, 0x00, 0x00, 0x00, 0x57, 0x45, 0x42, 0x50,
	0x56, 0x50, 0x38, 0x20, 0x30, 0x00, 0x00, 0x00, 0xd0, 0x01, 0x00, 0x9d,
	0x01, 0x2a, 0x01, 0x00, 0x01, 0x00, 0x01, 0x40, 0x26, 0x25, 0xa0, 0x02,
	0x74, 0xba, 0x01, 0xf8, 0x00, 0x03, 0xb0, 0x00, 0xfe, 0xf2, 0xeb, 0x7f,
	0xfc, 0xd8, 0x15, 0xcd, 0x73, 0xef, 0xf7, 0xff, 0xd2, 0xe0, 0xfd, 0x2e,
	0x0f, 0xd2, 0xe0, 0xfd, 0x2e, 0x0f, 0xfd, 0x29, 0x00, 0x00, 0x00, 0x00,
}[:68]

// makeDecompressionBombPNG builds a tiny PNG header declaring chosen
// dimensions, bit depth, color type, and interlace method without allocating a
// huge image.
func makeCustomHeaderPNG(w, h uint32, bitDepth, colorType, interlace byte) []byte {
	var buf bytes.Buffer
	buf.WriteString("\x89PNG\r\n\x1a\n")
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], w)
	binary.BigEndian.PutUint32(ihdr[4:8], h)
	ihdr[8] = bitDepth
	ihdr[9] = colorType
	ihdr[12] = interlace
	_ = binary.Write(&buf, binary.BigEndian, uint32(len(ihdr)))
	buf.WriteString("IHDR")
	buf.Write(ihdr)
	_ = binary.Write(&buf, binary.BigEndian, crc32.ChecksumIEEE(append([]byte("IHDR"), ihdr...)))
	_ = binary.Write(&buf, binary.BigEndian, uint32(0))
	buf.WriteString("IEND")
	_ = binary.Write(&buf, binary.BigEndian, crc32.ChecksumIEEE([]byte("IEND")))
	return buf.Bytes()
}

func makeDecompressionBombPNG(w, h uint32, bitDepth byte) []byte {
	return makeCustomHeaderPNG(w, h, bitDepth, 6, 0)
}

func newTestPreviewService(t *testing.T, stateDir, cfgPath string) *Service {
	t.Helper()
	fakeHome := filepath.Join(syntheticDirectory(t), "synthetic-home")
	if err := os.Mkdir(fakeHome, 0700); err != nil {
		t.Fatal(err)
	}
	return New(Config{
		StateDirectory: stateDir,
		ConfigFile:     cfgPath,
		Tool:           "/synthetic/absent/tool",
		environment:    []string{"HOME=" + fakeHome},
	})
}

func TestPreviewImageModesDownscaleMetadataStripAndIndexBeyond20(t *testing.T) {
	if !previewLiveSupported {
		t.Skip("live preview requires atomic openat support")
	}
	stateDir := syntheticDirectory(t)
	bundleDir := syntheticDirectory(t)
	cfgPath := writeTestRootsConfig(t, stateDir, object{"path": bundleDir, "mode": "bundles", "max_depth": 8})

	// Create 22 members so index 21 is past the 20-member HTTP JSON compaction cap.
	var members []previewFixtureMember
	pngPath := filepath.Join(bundleDir, "shot-wide.png")
	if err := os.WriteFile(pngPath, makePNGBytes(t, 1200, 600, false, "EMBEDDED_EXIF_MARKER"), 0600); err != nil {
		t.Fatal(err)
	}
	members = append(members, statPreviewMember(t, pngPath, "shot-wide.png", "png"))

	jpgPath := filepath.Join(bundleDir, "photo.jpeg")
	if err := os.WriteFile(jpgPath, makeJPEGBytes(t, 600, 1200), 0600); err != nil {
		t.Fatal(err)
	}
	members = append(members, statPreviewMember(t, jpgPath, "photo.jpeg", "jpeg"))

	gifPath := filepath.Join(bundleDir, "anim.gif")
	if err := os.WriteFile(gifPath, makeGIFBytes(t, 640, 320), 0600); err != nil {
		t.Fatal(err)
	}
	members = append(members, statPreviewMember(t, gifPath, "anim.gif", "gif"))

	// WebP fails closed with ErrPreviewUnsupported until a pure-Go WebP decoder is vendored.
	webpPath := filepath.Join(bundleDir, "unsupported.webp")
	if err := os.WriteFile(webpPath, makeValidVP8LWebP(16, 16), 0600); err != nil {
		t.Fatal(err)
	}
	members = append(members, statPreviewMember(t, webpPath, "unsupported.webp", "webp"))

	// High-entropy 480x480 PNG whose re-encoded PNG exceeds 256 KiB and falls back to JPEG.
	noisyPath := filepath.Join(bundleDir, "noisy.png")
	if err := os.WriteFile(noisyPath, makePNGBytes(t, 480, 480, true, ""), 0600); err != nil {
		t.Fatal(err)
	}
	members = append(members, statPreviewMember(t, noisyPath, "noisy.png", "png"))

	for i := len(members); i < 22; i++ {
		p := filepath.Join(bundleDir, fmt.Sprintf("extra-%02d.png", i))
		if err := os.WriteFile(p, makePNGBytes(t, 32, 32, false, ""), 0600); err != nil {
			t.Fatal(err)
		}
		members = append(members, statPreviewMember(t, p, filepath.Base(p), "png"))
	}

	const bundleID = "aa-0000000000000011"
	writeCustomInventory(t, stateDir, []object{makeBundleObject(bundleID, bundleDir, false, members)})

	s := newTestPreviewService(t, stateDir, cfgPath)
	defer s.Close()

	// HTTP inventory still compacts to 20 members and leaks no private member fields.
	view := s.View()
	if view.Status != "ok" || bytes.Contains(view.Inventory, []byte("extra-21.png")) || bytes.Contains(view.Inventory, []byte(`"mtime_ns"`)) {
		t.Fatalf("inventory compaction violated: %s", string(view.Inventory))
	}

	// Member index 21 (beyond the 20-member HTTP limit) is still previewable via internal index.
	res21, err := s.Preview(context.Background(), bundleID, 21, PreviewModeThumb)
	if err != nil || res21.ContentType != "image/png" || len(res21.Data) == 0 {
		t.Fatalf("member 21 preview failed: %v", err)
	}

	// PNG thumb downscales 1200x600 -> 480x240 and strips tEXt metadata.
	thumbPNG, err := s.Preview(context.Background(), bundleID, 0, PreviewModeThumb)
	if err != nil || thumbPNG.ContentType != "image/png" || len(thumbPNG.Data) > PreviewThumbOutputLimit {
		t.Fatalf("png thumb failed: err=%v ct=%s len=%d", err, thumbPNG.ContentType, len(thumbPNG.Data))
	}
	if bytes.Contains(thumbPNG.Data, []byte("EMBEDDED_EXIF_MARKER")) {
		t.Fatal("metadata chunk survived thumbnail re-encoding")
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(thumbPNG.Data))
	if err != nil || cfg.Width != 480 || cfg.Height != 240 {
		t.Fatalf("unexpected thumb dimensions: %dx%d err=%v", cfg.Width, cfg.Height, err)
	}

	// PNG full image preserves 1200x600 and strips metadata.
	fullPNG, err := s.Preview(context.Background(), bundleID, 0, PreviewModeImage)
	if err != nil || fullPNG.ContentType != "image/png" || bytes.Contains(fullPNG.Data, []byte("EMBEDDED_EXIF_MARKER")) {
		t.Fatalf("png image failed or kept metadata: err=%v ct=%s", err, fullPNG.ContentType)
	}
	cfg, _, err = image.DecodeConfig(bytes.NewReader(fullPNG.Data))
	if err != nil || cfg.Width != 1200 || cfg.Height != 600 {
		t.Fatalf("unexpected full image dimensions: %dx%d err=%v", cfg.Width, cfg.Height, err)
	}

	// Portrait JPEG downscales 600x1200 -> 240x480.
	thumbJPG, err := s.Preview(context.Background(), bundleID, 1, PreviewModeThumb)
	if err != nil || (thumbJPG.ContentType != "image/png" && thumbJPG.ContentType != "image/jpeg") {
		t.Fatalf("jpeg thumb failed: %v %s", err, thumbJPG.ContentType)
	}
	cfg, _, err = image.DecodeConfig(bytes.NewReader(thumbJPG.Data))
	if err != nil || cfg.Width != 240 || cfg.Height != 480 {
		t.Fatalf("unexpected portrait thumb dimensions: %dx%d err=%v", cfg.Width, cfg.Height, err)
	}
	fullJPG, err := s.Preview(context.Background(), bundleID, 1, PreviewModeImage)
	if err != nil || fullJPG.ContentType != "image/jpeg" {
		t.Fatalf("jpeg full image failed: %v %s", err, fullJPG.ContentType)
	}

	// GIF thumb and full image.
	if res, err := s.Preview(context.Background(), bundleID, 2, PreviewModeThumb); err != nil || len(res.Data) == 0 {
		t.Fatalf("gif thumb failed: %v", err)
	}
	if res, err := s.Preview(context.Background(), bundleID, 2, PreviewModeImage); err != nil || res.ContentType != "image/gif" {
		t.Fatalf("gif full failed: %v %s", err, res.ContentType)
	}

	// WebP fails closed as unsupported (no raw pass-through without a vendored decoder).
	for _, mode := range []PreviewMode{PreviewModeThumb, PreviewModeImage} {
		if _, err := s.Preview(context.Background(), bundleID, 3, mode); !errors.Is(err, ErrPreviewUnsupported) {
			t.Fatalf("webp %s expected ErrPreviewUnsupported, got %v", mode, err)
		}
	}

	// Noisy 480x480 PNG falls back to JPEG <= 256 KiB.
	noisyThumb, err := s.Preview(context.Background(), bundleID, 4, PreviewModeThumb)
	if err != nil || noisyThumb.ContentType != "image/jpeg" || len(noisyThumb.Data) > PreviewThumbOutputLimit {
		t.Fatalf("noisy png jpeg fallback failed: err=%v ct=%s len=%d", err, noisyThumb.ContentType, len(noisyThumb.Data))
	}
}

func TestPreviewRootConfinementBundleContainmentAndHardLinks(t *testing.T) {
	if !previewLiveSupported {
		t.Skip("live preview requires atomic openat support")
	}
	stateDir := syntheticDirectory(t)
	allowedRoot := syntheticDirectory(t)
	outsideDir := syntheticDirectory(t)
	shallowRoot := syntheticDirectory(t)
	shallowSub := filepath.Join(shallowRoot, "nested")
	protectedSub := filepath.Join(allowedRoot, "protected-zone")
	bundleSub := filepath.Join(allowedRoot, "bundle")
	for _, d := range []string{shallowSub, protectedSub, bundleSub} {
		if err := os.Mkdir(d, 0700); err != nil {
			t.Fatal(err)
		}
	}

	okFile := filepath.Join(bundleSub, "ok.png")
	outsideFile := filepath.Join(outsideDir, "outside.png")
	protectedFile := filepath.Join(protectedSub, "inside-protected.png")
	shallowDirect := filepath.Join(shallowRoot, "direct.png")
	shallowNested := filepath.Join(shallowSub, "nested.png")
	stateFile := filepath.Join(stateDir, "leaked.txt")
	secretFile := filepath.Join(outsideDir, ".env")
	hardlinkFile := filepath.Join(bundleSub, "hardlink.txt")
	singleFile := filepath.Join(allowedRoot, "loose.txt")

	pngBytes := makePNGBytes(t, 16, 16, false, "")
	for _, p := range []string{okFile, outsideFile, protectedFile, shallowDirect, shallowNested} {
		if err := os.WriteFile(p, pngBytes, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(stateFile, []byte("private state\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secretFile, []byte("API_KEY=secret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(secretFile, hardlinkFile); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(singleFile, []byte("loose text\n"), 0600); err != nil {
		t.Fatal(err)
	}

	okMember := statPreviewMember(t, okFile, "ok.png", "png")
	// Forged relativePath that does not resolve to member.path under bundlePath.
	mismatchedRel := okMember
	mismatchedRel.relativePath = "other-name.png"
	// Forged path outside bundlePath even though both are inside allowedRoot.
	outsideBundle := statPreviewMember(t, singleFile, "loose.txt", "txt")

	cfgPath := writeTestRootsConfig(t, stateDir,
		object{"path": allowedRoot, "mode": "discover", "max_depth": 8},
		object{"path": protectedSub, "mode": "protected", "max_depth": 8},
		object{"path": shallowRoot, "mode": "shallow", "max_depth": 0},
	)

	writeCustomInventory(t, stateDir, []object{
		makeBundleObject("aa-0000000000000101", bundleSub, false, []previewFixtureMember{
			okMember,      // 0: valid
			mismatchedRel, // 1: relativePath mismatch
			outsideBundle, // 2: path outside bundlePath
			statPreviewMember(t, hardlinkFile, "hardlink.txt", "txt"), // 3: hard link (nlink=2)
		}),
		makeBundleObject("aa-0000000000000102", outsideDir, false, []previewFixtureMember{
			statPreviewMember(t, outsideFile, "outside.png", "png"),
		}),
		makeBundleObject("aa-0000000000000103", protectedSub, false, []previewFixtureMember{
			statPreviewMember(t, protectedFile, "inside-protected.png", "png"),
		}),
		makeBundleObjectWithKind("aa-0000000000000104", shallowDirect, "files", false, []previewFixtureMember{
			statPreviewMember(t, shallowDirect, "direct.png", "png"),
		}),
		makeBundleObject("aa-0000000000000105", shallowSub, false, []previewFixtureMember{
			statPreviewMember(t, shallowNested, "nested.png", "png"),
		}),
		makeBundleObject("aa-0000000000000106", stateDir, false, []previewFixtureMember{
			statPreviewMember(t, stateFile, "leaked.txt", "txt"),
		}),
		makeBundleObjectWithKind("aa-0000000000000107", singleFile, "files", false, []previewFixtureMember{
			statPreviewMember(t, singleFile, "loose.txt", "txt"),
		}),
	})

	// Missing ConfigFile refuses all live previews.
	sMissing := newTestPreviewService(t, stateDir, filepath.Join(stateDir, "missing-roots.json"))
	defer sMissing.Close()
	if _, err := sMissing.Preview(context.Background(), "aa-0000000000000101", 0, PreviewModeThumb); !errors.Is(err, ErrPreviewNotFound) {
		t.Fatalf("missing roots config allowed live preview: %v", err)
	}

	// Group/world-writable ConfigFile refuses all live previews.
	unsafeCfg := writeTestRootsConfig(t, outsideDir, object{"path": allowedRoot, "mode": "discover", "max_depth": 8})
	if err := os.Chmod(unsafeCfg, 0664); err != nil {
		t.Fatal(err)
	}
	sUnsafe := newTestPreviewService(t, stateDir, unsafeCfg)
	defer sUnsafe.Close()
	if _, err := sUnsafe.Preview(context.Background(), "aa-0000000000000101", 0, PreviewModeThumb); !errors.Is(err, ErrPreviewNotFound) {
		t.Fatalf("group-writable roots config allowed live preview: %v", err)
	}

	// Symlink ConfigFile refuses all live previews.
	linkCfg := filepath.Join(outsideDir, "roots-link.json")
	if err := os.Symlink(cfgPath, linkCfg); err != nil {
		t.Fatal(err)
	}
	sLinkCfg := newTestPreviewService(t, stateDir, linkCfg)
	defer sLinkCfg.Close()
	if _, err := sLinkCfg.Preview(context.Background(), "aa-0000000000000101", 0, PreviewModeThumb); !errors.Is(err, ErrPreviewNotFound) {
		t.Fatalf("symlink roots config allowed live preview: %v", err)
	}

	// Owner-managed protected location under HOME (~/.t3/userdata) is refused even if listed as discover.
	fakeHome := syntheticDirectory(t)
	ownerManaged := filepath.Join(fakeHome, ".t3", "userdata", "browser-artifacts")
	if err := os.MkdirAll(ownerManaged, 0700); err != nil {
		t.Fatal(err)
	}
	ownerFile := filepath.Join(ownerManaged, "shot.png")
	if err := os.WriteFile(ownerFile, pngBytes, 0600); err != nil {
		t.Fatal(err)
	}
	ownerInvDir := syntheticDirectory(t)
	ownerCfg := writeTestRootsConfig(t, ownerInvDir, object{"path": ownerManaged, "mode": "discover", "max_depth": 8})
	writeCustomInventory(t, ownerInvDir, []object{
		makeBundleObject("aa-0000000000000199", ownerManaged, false, []previewFixtureMember{
			statPreviewMember(t, ownerFile, "shot.png", "png"),
		}),
	})
	sOwner := New(Config{
		StateDirectory: ownerInvDir,
		ConfigFile:     ownerCfg,
		Tool:           "/synthetic/absent/tool",
		environment:    []string{"HOME=" + fakeHome},
	})
	defer sOwner.Close()
	if _, err := sOwner.Preview(context.Background(), "aa-0000000000000199", 0, PreviewModeThumb); !errors.Is(err, ErrPreviewNotFound) {
		t.Fatalf("owner-managed protected path allowed live preview: %v", err)
	}

	// Symlinked owner-managed location (~/.t3/userdata -> allowedRoot/aliased-t3)
	// must block reads under allowedRoot/aliased-t3 via directory identity while
	// keeping unrelated siblings under allowedRoot previewable.
	aliasHome := syntheticDirectory(t)
	if err := os.Mkdir(filepath.Join(aliasHome, ".t3"), 0700); err != nil {
		t.Fatal(err)
	}
	aliasedT3 := filepath.Join(allowedRoot, "aliased-t3")
	if err := os.Mkdir(aliasedT3, 0700); err != nil {
		t.Fatal(err)
	}
	aliasedFile := filepath.Join(aliasedT3, "leaked.png")
	if err := os.WriteFile(aliasedFile, pngBytes, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(aliasedT3, filepath.Join(aliasHome, ".t3", "userdata")); err != nil {
		t.Fatal(err)
	}
	aliasInvDir := syntheticDirectory(t)
	aliasCfg := writeTestRootsConfig(t, aliasInvDir, object{"path": allowedRoot, "mode": "discover", "max_depth": 8})
	writeCustomInventory(t, aliasInvDir, []object{
		makeBundleObject("aa-0000000000000198", aliasedT3, false, []previewFixtureMember{
			statPreviewMember(t, aliasedFile, "leaked.png", "png"),
		}),
		makeBundleObject("aa-0000000000000197", bundleSub, false, []previewFixtureMember{
			okMember,
		}),
	})
	sAlias := New(Config{
		StateDirectory: aliasInvDir,
		ConfigFile:     aliasCfg,
		Tool:           "/synthetic/absent/tool",
		environment:    []string{"HOME=" + aliasHome},
	})
	defer sAlias.Close()
	if _, err := sAlias.Preview(context.Background(), "aa-0000000000000198", 0, PreviewModeThumb); !errors.Is(err, ErrPreviewNotFound) {
		t.Fatalf("symlinked owner-managed target allowed live preview: %v", err)
	}
	if _, err := sAlias.Preview(context.Background(), "aa-0000000000000197", 0, PreviewModeThumb); err != nil {
		t.Fatalf("unrelated sibling under allowedRoot was disabled by nested protected target: %v", err)
	}

	// Shallow root at HOME containing ~/.t3 must still allow direct non-protected children of HOME.
	homeShallowFile := filepath.Join(aliasHome, "direct.png")
	if err := os.WriteFile(homeShallowFile, pngBytes, 0600); err != nil {
		t.Fatal(err)
	}
	homeShallowInvDir := syntheticDirectory(t)
	homeShallowCfg := fmt.Sprintf(`{"schema":%q,"roots":[{"path":"~","mode":"shallow","max_depth":0}],"limits":{"max_files":99999999999999999999999999999,"max_seconds":30}}`, rootsConfigSchema)
	homeShallowCfgPath := filepath.Join(homeShallowInvDir, "roots.json")
	if err := os.WriteFile(homeShallowCfgPath, []byte(homeShallowCfg), 0600); err != nil {
		t.Fatal(err)
	}
	writeCustomInventory(t, homeShallowInvDir, []object{
		makeBundleObjectWithKind("aa-0000000000000196", homeShallowFile, "files", false, []previewFixtureMember{
			statPreviewMember(t, homeShallowFile, "direct.png", "png"),
		}),
	})
	sHomeShallow := New(Config{
		StateDirectory: homeShallowInvDir,
		ConfigFile:     homeShallowCfgPath,
		Tool:           "/synthetic/absent/tool",
		environment:    []string{"HOME=" + aliasHome},
	})
	defer sHomeShallow.Close()
	if _, err := sHomeShallow.Preview(context.Background(), "aa-0000000000000196", 0, PreviewModeThumb); err != nil {
		t.Fatalf("shallow root at HOME or big.Int max_files rejected valid direct child: %v", err)
	}

	// Invalid max_depth and limits values in roots.json must fail closed.
	for name, raw := range map[string]string{
		"negative-depth":  fmt.Sprintf(`{"schema":%q,"roots":[{"path":%q,"mode":"discover","max_depth":-1}]}`, rootsConfigSchema, allowedRoot),
		"huge-depth":      fmt.Sprintf(`{"schema":%q,"roots":[{"path":%q,"mode":"discover","max_depth":101}]}`, rootsConfigSchema, allowedRoot),
		"string-depth":    fmt.Sprintf(`{"schema":%q,"roots":[{"path":%q,"mode":"discover","max_depth":"8"}]}`, rootsConfigSchema, allowedRoot),
		"zero-max-files":  fmt.Sprintf(`{"schema":%q,"roots":[{"path":%q,"mode":"discover","max_depth":8}],"limits":{"max_files":0}}`, rootsConfigSchema, allowedRoot),
		"neg-max-seconds": fmt.Sprintf(`{"schema":%q,"roots":[{"path":%q,"mode":"discover","max_depth":8}],"limits":{"max_seconds":-5}}`, rootsConfigSchema, allowedRoot),
		"bad-limits-type": fmt.Sprintf(`{"schema":%q,"roots":[{"path":%q,"mode":"discover","max_depth":8}],"limits":"bad"}`, rootsConfigSchema, allowedRoot),
	} {
		badCfg := filepath.Join(outsideDir, "bad-"+name+".json")
		if err := os.WriteFile(badCfg, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		sBad := newTestPreviewService(t, stateDir, badCfg)
		_, err := sBad.Preview(context.Background(), "aa-0000000000000101", 0, PreviewModeThumb)
		sBad.Close()
		if !errors.Is(err, ErrPreviewNotFound) {
			t.Fatalf("invalid roots config %s allowed preview: %v", name, err)
		}
	}

	s := newTestPreviewService(t, stateDir, cfgPath)
	defer s.Close()

	// Valid directory member, valid files member, and valid shallow direct child succeed.
	if _, err := s.Preview(context.Background(), "aa-0000000000000101", 0, PreviewModeThumb); err != nil {
		t.Fatalf("valid member refused: %v", err)
	}
	if _, err := s.Preview(context.Background(), "aa-0000000000000104", 0, PreviewModeThumb); err != nil {
		t.Fatalf("valid shallow direct member refused: %v", err)
	}
	if _, err := s.Preview(context.Background(), "aa-0000000000000107", 0, PreviewModeText); err != nil {
		t.Fatalf("valid files bundle member refused: %v", err)
	}

	// Mismatched relativePath, path outside bundle, hard link, outside root,
	// protected root override, shallow nested dir, and state dir are all refused.
	for _, tc := range []struct {
		name   string
		bundle string
		idx    int
		mode   PreviewMode
	}{
		{"mismatched-rel", "aa-0000000000000101", 1, PreviewModeThumb},
		{"outside-bundle", "aa-0000000000000101", 2, PreviewModeText},
		{"hardlink", "aa-0000000000000101", 3, PreviewModeText},
		{"outside-roots", "aa-0000000000000102", 0, PreviewModeThumb},
		{"protected-root", "aa-0000000000000103", 0, PreviewModeThumb},
		{"shallow-nested", "aa-0000000000000105", 0, PreviewModeThumb},
		{"state-dir", "aa-0000000000000106", 0, PreviewModeText},
	} {
		if _, err := s.Preview(context.Background(), tc.bundle, tc.idx, tc.mode); !errors.Is(err, ErrPreviewNotFound) {
			t.Fatalf("%s was not refused with ErrPreviewNotFound: got %v", tc.name, err)
		}
	}

	// Updating roots.json in-place while preserving exact file size AND mtime
	// must still detect the revoked grant and clear cached previews.
	if items, _ := s.previewCache.stats(); items == 0 {
		t.Fatal("expected cached preview before roots update")
	}
	sameLenAllow := fmt.Sprintf(`{"schema":%q,"roots":[{"path":%q,"mode":"discover","max_depth":8}]}  `, rootsConfigSchema, allowedRoot)
	sameLenDeny := fmt.Sprintf(`{"schema":%q,"roots":[{"path":%q,"mode":"protected","max_depth":8}]} `, rootsConfigSchema, allowedRoot)
	if len(sameLenAllow) != len(sameLenDeny) {
		t.Fatalf("test setup length mismatch: %d vs %d", len(sameLenAllow), len(sameLenDeny))
	}
	if err := os.WriteFile(cfgPath, []byte(sameLenAllow), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Preview(context.Background(), "aa-0000000000000101", 0, PreviewModeThumb); err != nil {
		t.Fatalf("expected preview allowed before in-place edit: %v", err)
	}
	beforeStat, err := os.Lstat(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	fInPlace, err := os.OpenFile(cfgPath, os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fInPlace.Write([]byte(sameLenDeny)); err != nil {
		fInPlace.Close()
		t.Fatal(err)
	}
	fInPlace.Close()
	if err := os.Chtimes(cfgPath, beforeStat.ModTime(), beforeStat.ModTime()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Preview(context.Background(), "aa-0000000000000101", 0, PreviewModeThumb); !errors.Is(err, ErrPreviewNotFound) {
		t.Fatalf("cached preview survived in-place same-size same-mtime roots.json revocation: %v", err)
	}
	if items, _ := s.previewCache.stats(); items != 0 {
		t.Fatalf("expected cache cleared after in-place roots.json update, got %d items", items)
	}
}

func TestPreviewConfinementSymlinkFIFOUIDAndDrift(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("unix confinement test")
	}
	stateDir := syntheticDirectory(t)
	bundleDir := syntheticDirectory(t)
	realSub := filepath.Join(bundleDir, "real")
	if err := os.Mkdir(realSub, 0700); err != nil {
		t.Fatal(err)
	}
	linkParent := filepath.Join(bundleDir, "linked-dir")
	if err := os.Symlink(realSub, linkParent); err != nil {
		t.Fatal(err)
	}

	okPath := filepath.Join(realSub, "ok.png")
	if err := os.WriteFile(okPath, makePNGBytes(t, 20, 20, false, ""), 0600); err != nil {
		t.Fatal(err)
	}
	symlinkLeaf := filepath.Join(realSub, "leaf-link.png")
	if err := os.Symlink(okPath, symlinkLeaf); err != nil {
		t.Fatal(err)
	}
	fifoPath := filepath.Join(realSub, "pipe.png")
	if err := syscall.Mkfifo(fifoPath, 0600); err != nil {
		t.Fatal(err)
	}
	dirAsFilePath := filepath.Join(realSub, "dir-as-file.png")
	if err := os.Mkdir(dirAsFilePath, 0700); err != nil {
		t.Fatal(err)
	}
	driftSizePath := filepath.Join(realSub, "drift-size.txt")
	if err := os.WriteFile(driftSizePath, []byte("hello\n"), 0600); err != nil {
		t.Fatal(err)
	}
	driftMtimePath := filepath.Join(realSub, "drift-mtime.txt")
	if err := os.WriteFile(driftMtimePath, []byte("hello\n"), 0600); err != nil {
		t.Fatal(err)
	}
	driftInoPath := filepath.Join(realSub, "drift-ino.txt")
	if err := os.WriteFile(driftInoPath, []byte("hello\n"), 0600); err != nil {
		t.Fatal(err)
	}

	okMember := statPreviewMember(t, okPath, "real/ok.png", "png")

	// Leaf UID and Nlink checks run even under CGO_ENABLED=0.
	info, err := os.Lstat(okPath)
	if err != nil {
		t.Fatal(err)
	}
	st := *info.Sys().(*syscall.Stat_t)
	st.Uid++
	if err := verifyOpenedMember(artifactOwnerInfo{info, st}, indexedMember{
		dev: okMember.dev, ino: okMember.ino, size: okMember.size, mtimeNS: okMember.mtimeNS,
	}, uint32(os.Getuid())); !errors.Is(err, ErrPreviewNotFound) {
		t.Fatalf("leaf foreign UID not refused: %v", err)
	}
	stLink := *info.Sys().(*syscall.Stat_t)
	stLink.Nlink = 2
	if err := verifyOpenedMember(artifactOwnerInfo{info, stLink}, indexedMember{
		dev: okMember.dev, ino: okMember.ino, size: okMember.size, mtimeNS: okMember.mtimeNS,
	}, uint32(os.Getuid())); !errors.Is(err, ErrPreviewNotFound) {
		t.Fatalf("leaf multiply-linked inode not refused: %v", err)
	}

	if !previewLiveSupported {
		t.Skip("live preview open checks require atomic openat support")
	}

	cfgPath := writeTestRootsConfig(t, stateDir, object{"path": bundleDir, "mode": "bundles", "max_depth": 8})

	viaLinkParent := okMember
	viaLinkParent.path = filepath.Join(linkParent, "ok.png")
	viaLinkParent.relativePath = "linked-dir/ok.png"

	leafLinkMember := okMember
	leafLinkMember.path = symlinkLeaf
	leafLinkMember.relativePath = "real/leaf-link.png"

	fifoMember := statPreviewMember(t, fifoPath, "real/pipe.png", "png")
	dirMember := statPreviewMember(t, dirAsFilePath, "real/dir-as-file.png", "png")
	traversalMember := okMember
	traversalMember.path = realSub + "/../real/ok.png"
	relTraversalMember := okMember
	relTraversalMember.relativePath = "../ok.png"

	driftSizeMember := statPreviewMember(t, driftSizePath, "real/drift-size.txt", "txt")
	driftMtimeMember := statPreviewMember(t, driftMtimePath, "real/drift-mtime.txt", "txt")
	driftInoMember := statPreviewMember(t, driftInoPath, "real/drift-ino.txt", "txt")

	const normalID = "aa-0000000000000021"
	const protectedID = "aa-0000000000000022"
	writeCustomInventory(t, stateDir, []object{
		makeBundleObject(normalID, bundleDir, false, []previewFixtureMember{
			okMember,           // 0
			viaLinkParent,      // 1
			leafLinkMember,     // 2
			fifoMember,         // 3
			dirMember,          // 4
			traversalMember,    // 5
			relTraversalMember, // 6
			driftSizeMember,    // 7
			driftMtimeMember,   // 8
			driftInoMember,     // 9
		}),
		makeBundleObject(protectedID, bundleDir, true, []previewFixtureMember{okMember}),
	})

	// Introduce live post-scan drift on members 7, 8, 9.
	if err := os.WriteFile(driftSizePath, []byte("hello world changed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	later := time.Unix(0, driftMtimeMember.mtimeNS).Add(2 * time.Second)
	if err := os.Chtimes(driftMtimePath, later, later); err != nil {
		t.Fatal(err)
	}
	// Replace inode while preserving exact size and mtime.
	replacement := filepath.Join(realSub, "replacement.tmp")
	if err := os.WriteFile(replacement, []byte("hello\n"), 0600); err != nil {
		t.Fatal(err)
	}
	origTime := time.Unix(0, driftInoMember.mtimeNS)
	if err := os.Chtimes(replacement, origTime, origTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, driftInoPath); err != nil {
		t.Fatal(err)
	}

	s := newTestPreviewService(t, stateDir, cfgPath)
	defer s.Close()

	// Baseline ok file works.
	if _, err := s.Preview(context.Background(), normalID, 0, PreviewModeThumb); err != nil {
		t.Fatalf("baseline preview failed: %v", err)
	}

	// Protected bundle unconditionally refused.
	if _, err := s.Preview(context.Background(), protectedID, 0, PreviewModeThumb); !errors.Is(err, ErrPreviewNotFound) {
		t.Fatalf("protected bundle not refused: %v", err)
	}

	// Symlink ancestor, symlink leaf, FIFO (must not block), dir, traversal all return ErrPreviewNotFound.
	for _, idx := range []int{1, 2, 3, 4, 5, 6} {
		if _, err := s.Preview(context.Background(), normalID, idx, PreviewModeThumb); !errors.Is(err, ErrPreviewNotFound) {
			t.Fatalf("member %d expected ErrPreviewNotFound, got %v", idx, err)
		}
	}

	// Size, mtime, and inode replacement drift all return ErrPreviewChanged.
	for _, idx := range []int{7, 8, 9} {
		if _, err := s.Preview(context.Background(), normalID, idx, PreviewModeText); !errors.Is(err, ErrPreviewChanged) {
			t.Fatalf("drifted member %d expected ErrPreviewChanged, got %v", idx, err)
		}
	}

	s.currentUID = func() uint32 { return uint32(os.Getuid()) + 1 }
	if _, err := s.Preview(context.Background(), normalID, 0, PreviewModeThumb); !errors.Is(err, ErrPreviewNotFound) {
		t.Fatalf("UID mismatch not refused: %v", err)
	}
}

func TestPreviewFailsClosedWithoutNativeOpen(t *testing.T) {
	if previewLiveSupported {
		t.Skip("only exercises fail-closed !cgo / unsupported build")
	}
	stateDir := syntheticDirectory(t)
	bundleDir := syntheticDirectory(t)
	cfgPath := writeTestRootsConfig(t, stateDir, object{"path": bundleDir, "mode": "bundles", "max_depth": 8})
	p := filepath.Join(bundleDir, "ok.png")
	if err := os.WriteFile(p, makePNGBytes(t, 16, 16, false, ""), 0600); err != nil {
		t.Fatal(err)
	}
	writeCustomInventory(t, stateDir, []object{
		makeBundleObject("aa-0000000000000029", bundleDir, false, []previewFixtureMember{
			statPreviewMember(t, p, "ok.png", "png"),
		}),
	})
	s := newTestPreviewService(t, stateDir, cfgPath)
	defer s.Close()
	if _, err := s.Preview(context.Background(), "aa-0000000000000029", 0, PreviewModeThumb); !errors.Is(err, ErrPreviewNotFound) {
		t.Fatalf("expected fail-closed ErrPreviewNotFound without native open, got %v", err)
	}
}

func TestPreviewSensitivePathRefusals(t *testing.T) {
	stateDir := syntheticDirectory(t)
	bundleDir := syntheticDirectory(t)
	cfgPath := writeTestRootsConfig(t, stateDir, object{"path": bundleDir, "mode": "bundles", "max_depth": 8})

	sensitiveNames := []string{
		".env",
		".env.local",
		".ENV",
		"credentials.json",
		"credentials-backup.png",
		"CREDENTIALS.txt",
		"auth.json",
		"settings.json",
		"foo.cookies",
		"server.key",
		"cert.pem",
		"bundle.p12",
		"bundle.pfx",
		"vault.kdbx",
		"my_token.txt",
		"secret.yaml",
		"id_ed25519",
		"id_rsa.pub",
		".netrc",
		".npmrc",
		".pypirc",
	}
	sensitiveDirs := []string{".ssh", ".aws", ".gnupg", ".config", ".keychain"}

	var members []previewFixtureMember
	for _, name := range sensitiveNames {
		p := filepath.Join(bundleDir, name)
		content := []byte("sensitive content\n")
		if strings.HasSuffix(strings.ToLower(name), ".png") {
			content = makePNGBytes(t, 8, 8, false, "")
		}
		if err := os.WriteFile(p, content, 0600); err != nil {
			t.Fatal(err)
		}
		members = append(members, statPreviewMember(t, p, name, "txt"))
	}
	for _, dirName := range sensitiveDirs {
		sub := filepath.Join(bundleDir, dirName)
		if err := os.Mkdir(sub, 0700); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(sub, "harmless.txt")
		if err := os.WriteFile(p, []byte("inside sensitive dir\n"), 0600); err != nil {
			t.Fatal(err)
		}
		members = append(members, statPreviewMember(t, p, dirName+"/harmless.txt", "txt"))
	}

	const bundleID = "aa-0000000000000031"
	writeCustomInventory(t, stateDir, []object{makeBundleObject(bundleID, bundleDir, false, members)})

	s := newTestPreviewService(t, stateDir, cfgPath)
	defer s.Close()

	for i, m := range members {
		for _, mode := range []PreviewMode{PreviewModeThumb, PreviewModeImage, PreviewModeText} {
			if _, err := s.Preview(context.Background(), bundleID, i, mode); !errors.Is(err, ErrPreviewNotFound) {
				t.Fatalf("sensitive member %q (%s) not uniformly refused: got %v", m.relativePath, mode, err)
			}
		}
	}
}

func TestPreviewDecodeMemoryBudgetAndOutputCaps(t *testing.T) {
	// WebP has no vendored pure-Go decoder and must fail closed as unsupported.
	if _, _, err := renderRasterPreview(makeValidVP8LWebP(1, 1), "webp", PreviewModeThumb); !errors.Is(err, ErrPreviewUnsupported) {
		t.Fatalf("webp was not refused as unsupported: %v", err)
	}
	if _, _, err := renderRasterPreview(real1x1VP8LossyWebP, "webp", PreviewModeImage); !errors.Is(err, ErrPreviewUnsupported) {
		t.Fatalf("lossy webp was not refused as unsupported: %v", err)
	}

	// 16-bit RGBA PNG under pixel cap (4000x3000 = 12M <= 16M) but over 64 MiB decoded RAM cap (96 MiB).
	bomb16 := makeDecompressionBombPNG(4000, 3000, 16)
	if validatePNGDecodeBudget(bomb16, image.Config{Width: 4000, Height: 3000, ColorModel: color.NRGBA64Model}) {
		t.Fatal("validatePNGDecodeBudget accepted 16-bit RGBA 96 MiB bomb")
	}
	if _, _, err := renderRasterPreview(bomb16, "png", PreviewModeThumb); !errors.Is(err, ErrPreviewUnsupported) {
		t.Fatalf("16-bit RGBA decoded-RAM bomb accepted: %v", err)
	}

	// 16-bit Grayscale PNG (colorType=0, 3000x3000 = 9M pixels) can expand 4x
	// with tRNS to 72 MiB NRGBA64 > 64 MiB and must be rejected pre-decode.
	bombGray16 := makeCustomHeaderPNG(3000, 3000, 16, 0, 0)
	if validatePNGDecodeBudget(bombGray16, image.Config{Width: 3000, Height: 3000, ColorModel: color.Gray16Model}) {
		t.Fatal("validatePNGDecodeBudget accepted 16-bit grayscale tRNS expansion bomb")
	}
	if _, _, err := renderRasterPreview(bombGray16, "png", PreviewModeThumb); !errors.Is(err, ErrPreviewUnsupported) {
		t.Fatalf("16-bit grayscale tRNS expansion bomb accepted: %v", err)
	}

	// Adam7 interlaced 8-bit RGBA PNG (3500x3500 = 49 MiB full + pass image > 64 MiB)
	// must be rejected pre-decode.
	bombAdam7 := makeCustomHeaderPNG(3500, 3500, 8, 6, 1)
	if validatePNGDecodeBudget(bombAdam7, image.Config{Width: 3500, Height: 3500, ColorModel: color.NRGBAModel}) {
		t.Fatal("validatePNGDecodeBudget accepted Adam7 interlaced PNG exceeding 64 MiB")
	}
	if _, _, err := renderRasterPreview(bombAdam7, "png", PreviewModeThumb); !errors.Is(err, ErrPreviewUnsupported) {
		t.Fatalf("Adam7 interlaced PNG exceeding 64 MiB peak memory accepted: %v", err)
	}

	// PNG at 4096x4093: pixels (67,059,712) + row buffers (32,770) = 67,092,482 <= 64 MiB,
	// so it fits without the inflater allowance and exceeds 64 MiB (67,158,018) only with it.
	nearLimitPNG := makeCustomHeaderPNG(4096, 4093, 8, 6, 0)
	if validatePNGDecodeBudget(nearLimitPNG, image.Config{Width: 4096, Height: 4093, ColorModel: color.NRGBAModel}) {
		t.Fatal("validatePNGDecodeBudget missed inflater overhead near 64 MiB boundary")
	}

	// Progressive 4:4:4 JPEG (SOF2) declaring 4000x4000 (~183 MiB coeff buffers)
	// must be rejected directly by validateJPEGDecodeBudget before decode.
	prog444 := []byte{
		0xff, 0xd8, // SOI
		0xff, 0xc2, 0x00, 0x11, // SOF2, length 17
		0x08,       // 8-bit precision
		0x0f, 0xa0, // height 4000
		0x0f, 0xa0, // width 4000
		0x03,             // 3 components (YCbCr)
		0x01, 0x11, 0x00, // Y  1x1 (4:4:4)
		0x02, 0x11, 0x01, // Cb 1x1
		0x03, 0x11, 0x01, // Cr 1x1
		0xff, 0xd9, // EOI
	}
	if validateJPEGDecodeBudget(prog444, image.Config{Width: 4000, Height: 4000, ColorModel: color.YCbCrModel}) {
		t.Fatal("validateJPEGDecodeBudget accepted progressive 4:4:4 4000x4000 bomb")
	}
	if _, _, err := renderRasterPreview(prog444, "jpeg", PreviewModeThumb); !errors.Is(err, ErrPreviewUnsupported) {
		t.Fatalf("progressive 4:4:4 JPEG decode-budget bomb accepted: %v", err)
	}

	// Progressive 3-component JPEG with late extended APP14 (after SOF2, >12 bytes)
	// at 2048x1800 (coeff 42.2 MiB + planes 10.5 MiB + RGBA 14.1 MiB = 66.8 MiB > 64 MiB).
	progLateAPP14 := []byte{
		0xff, 0xd8,
		0xff, 0xc2, 0x00, 0x11,
		0x08,
		0x07, 0x08, // height 1800
		0x08, 0x00, // width 2048
		0x03,
		0x01, 0x11, 0x00,
		0x02, 0x11, 0x01,
		0x03, 0x11, 0x01,
		0xff, 0xee, 0x00, 0x10, 'A', 'd', 'o', 'b', 'e', 0, 0, 0, 0, 0, 0, 0, 0, 0,
		0xff, 0xd9,
	}
	if validateJPEGDecodeBudget(progLateAPP14, image.Config{Width: 2048, Height: 1800, ColorModel: color.YCbCrModel}) {
		t.Fatal("validateJPEGDecodeBudget accepted progressive JPEG with late APP14 exceeding 64 MiB")
	}
	if _, _, err := renderRasterPreview(progLateAPP14, "jpeg", PreviewModeThumb); !errors.Is(err, ErrPreviewUnsupported) {
		t.Fatalf("progressive JPEG with late APP14 exceeding 64 MiB accepted: %v", err)
	}

	// Progressive 3-component JPEG with nonstandard flex sampling (Y=1x1, Cb=2x2, Cr=1x1)
	// at 2560x2048: Go allocates 3 full padded planes (15 MiB) + coeffs (30 MiB) + RGBA (20 MiB) = 65 MiB > 64 MiB.
	progFlex := []byte{
		0xff, 0xd8,
		0xff, 0xc2, 0x00, 0x11,
		0x08,
		0x08, 0x00, // height 2048
		0x0a, 0x00, // width 2560
		0x03,
		0x01, 0x11, 0x00, // Y 1x1
		0x02, 0x22, 0x01, // Cb 2x2 (triggers flex mode)
		0x03, 0x11, 0x01, // Cr 1x1
		0xff, 0xd9,
	}
	if validateJPEGDecodeBudget(progFlex, image.Config{Width: 2560, Height: 2048, ColorModel: color.YCbCrModel}) {
		t.Fatal("validateJPEGDecodeBudget accepted nonstandard flex-mode progressive JPEG exceeding 64 MiB")
	}
	if _, _, err := renderRasterPreview(progFlex, "jpeg", PreviewModeThumb); !errors.Is(err, ErrPreviewUnsupported) {
		t.Fatalf("nonstandard flex-mode progressive JPEG exceeding 64 MiB accepted: %v", err)
	}

	// Stuffed FF 00 byte pair before SOF must be rejected by JPEG preflight.
	// The 00 04 00 00 bytes after FF 00 would parse as a valid 4-byte segment
	// landing cleanly on the small 512x512 SOF0 if FF 00 were not explicitly rejected.
	stuffedBeforeSOF := []byte{
		0xff, 0xd8,
		0xff, 0x00, // stuffed byte before SOF
		0x00, 0x04, 0x00, 0x00,
		0xff, 0xc0, 0x00, 0x11,
		0x08, 0x02, 0x00, 0x02, 0x00,
		0x03,
		0x01, 0x11, 0x00,
		0x02, 0x11, 0x01,
		0x03, 0x11, 0x01,
		0xff, 0xd9,
	}
	if validateJPEGDecodeBudget(stuffedBeforeSOF, image.Config{Width: 512, Height: 512, ColorModel: color.YCbCrModel}) {
		t.Fatal("validateJPEGDecodeBudget accepted stuffed FF 00 before SOF")
	}

	// Progressive 4-component CMYK 2048x1600 allocates 50 MiB coeff + 12.5 MiB
	// planes + 12.5 MiB final CMYK = 75 MiB > 64 MiB and must be rejected.
	progCMYK := []byte{
		0xff, 0xd8, // SOI
		0xff, 0xc2, 0x00, 0x14, // SOF2, length 20
		0x08,       // 8-bit precision
		0x06, 0x40, // height 1600
		0x08, 0x00, // width 2048
		0x04,             // 4 components (CMYK)
		0x01, 0x11, 0x00, // C 1x1
		0x02, 0x11, 0x01, // M 1x1
		0x03, 0x11, 0x01, // Y 1x1
		0x04, 0x11, 0x00, // K 1x1
		0xff, 0xd9, // EOI
	}
	if validateJPEGDecodeBudget(progCMYK, image.Config{Width: 2048, Height: 1600, ColorModel: color.CMYKModel}) {
		t.Fatal("validateJPEGDecodeBudget accepted progressive 2048x1600 CMYK JPEG exceeding 64 MiB")
	}
	if _, _, err := renderRasterPreview(progCMYK, "jpeg", PreviewModeThumb); !errors.Is(err, ErrPreviewUnsupported) {
		t.Fatalf("progressive 2048x1600 CMYK JPEG exceeding 64 MiB peak memory accepted: %v", err)
	}

	// Smaller progressive 4:4:4 JPEG within 64 MiB budget passes preflight.
	progSmall := bytes.Clone(prog444)
	binary.BigEndian.PutUint16(progSmall[7:9], 512)
	binary.BigEndian.PutUint16(progSmall[9:11], 512)
	if !validateJPEGDecodeBudget(progSmall, image.Config{Width: 512, Height: 512, ColorModel: color.YCbCrModel}) {
		t.Fatal("small progressive JPEG failed decode budget preflight")
	}

	// limitedBuffer aborts on overflow and drops its backing allocation completely.
	lb := limitedBuffer{limit: 16}
	if _, err := lb.Write([]byte("0123456789")); err != nil {
		t.Fatalf("write within limit failed: %v", err)
	}
	if _, err := lb.Write([]byte("0123456789")); !errors.Is(err, errOutputLimitExceeded) {
		t.Fatalf("expected errOutputLimitExceeded, got %v", err)
	}
	if lb.buf.Len() != 0 || lb.buf.Cap() != 0 {
		t.Fatalf("limitedBuffer retained allocation after overflow: len=%d cap=%d", lb.buf.Len(), lb.buf.Cap())
	}
}

func TestPreviewSpoofingBombOversizedAndUnsupported(t *testing.T) {
	if !previewLiveSupported {
		t.Skip("live preview requires atomic openat support")
	}
	stateDir := syntheticDirectory(t)
	bundleDir := syntheticDirectory(t)
	cfgPath := writeTestRootsConfig(t, stateDir, object{"path": bundleDir, "mode": "bundles", "max_depth": 8})

	writeFile := func(name string, data []byte, fileType string) previewFixtureMember {
		p := filepath.Join(bundleDir, name)
		if err := os.WriteFile(p, data, 0600); err != nil {
			t.Fatal(err)
		}
		return statPreviewMember(t, p, name, fileType)
	}

	oversizedPath := filepath.Join(bundleDir, "huge.png")
	f, err := os.OpenFile(oversizedPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("\x89PNG\r\n\x1a\n")); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Truncate(PreviewImageReadLimit + 1); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()

	members := []previewFixtureMember{
		writeFile("html-spoof.png", []byte("<!doctype html><script>alert(1)</script>"), "png"),               // 0
		writeFile("elf-spoof.png", []byte("\x7fELF\x02\x01\x01\x00\x00\x00\x00\x00\x00\x00\x00\x00"), "png"), // 1
		writeFile("vector.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script/></svg>`), "svg"),    // 2
		writeFile("bomb-edge.png", makeDecompressionBombPNG(9000, 100, 8), "png"),                            // 3
		writeFile("bomb-pixels.png", makeDecompressionBombPNG(5000, 5000, 8), "png"),                         // 4
		statPreviewMember(t, oversizedPath, "huge.png", "png"),                                               // 5
		writeFile("bad.webp", []byte("RIFF\x10\x00\x00\x00WEBPVPX01234567890"), "webp"),                      // 6
		writeFile("png-as-jpg.jpg", makePNGBytes(t, 8, 8, false, ""), "jpg"),                                 // 7
		writeFile("doc.pdf", []byte("%PDF-1.7\n"), "pdf"),                                                    // 8
	}

	const bundleID = "aa-0000000000000041"
	writeCustomInventory(t, stateDir, []object{makeBundleObject(bundleID, bundleDir, false, members)})

	s := newTestPreviewService(t, stateDir, cfgPath)
	defer s.Close()

	for _, idx := range []int{0, 1, 2, 3, 4, 6, 7, 8} {
		for _, mode := range []PreviewMode{PreviewModeThumb, PreviewModeImage} {
			if _, err := s.Preview(context.Background(), bundleID, idx, mode); !errors.Is(err, ErrPreviewUnsupported) {
				t.Fatalf("member %d (%s) expected ErrPreviewUnsupported, got %v", idx, mode, err)
			}
		}
	}
	if _, err := s.Preview(context.Background(), bundleID, 5, PreviewModeThumb); !errors.Is(err, ErrPreviewTooLarge) {
		t.Fatalf("oversized image expected ErrPreviewTooLarge, got %v", err)
	}
	if _, err := s.Preview(context.Background(), bundleID, 2, PreviewModeText); !errors.Is(err, ErrPreviewUnsupported) {
		t.Fatalf("svg text preview should be unsupported, got %v", err)
	}
	if _, err := s.Preview(context.Background(), bundleID, 8, PreviewModeText); !errors.Is(err, ErrPreviewUnsupported) {
		t.Fatalf("pdf text preview should be unsupported, got %v", err)
	}
}

func TestPreviewRejectsLoneSurrogateMemberPaths(t *testing.T) {
	if rawJSONStringHasLoneSurrogate(json.RawMessage(`"/synthetic/normal.txt"`)) {
		t.Fatal("normal path flagged as lone surrogate")
	}
	if rawJSONStringHasLoneSurrogate(json.RawMessage(`"/synthetic/emoji-\ud83d\ude00.txt"`)) {
		t.Fatal("valid surrogate pair flagged as lone surrogate")
	}
	if rawJSONStringHasLoneSurrogate(json.RawMessage(`"/synthetic/escaped-\\udc80.txt"`)) {
		t.Fatal("escaped backslash literal flagged as lone surrogate")
	}
	if !rawJSONStringHasLoneSurrogate(json.RawMessage(`"/synthetic/bad-\udc80.txt"`)) {
		t.Fatal("lone low surrogate not detected")
	}
	if !rawJSONStringHasLoneSurrogate(json.RawMessage(`"/synthetic/bad-\ud800.txt"`)) {
		t.Fatal("lone high surrogate not detected")
	}

	if !previewLiveSupported {
		return
	}
	stateDir := syntheticDirectory(t)
	bundleDir := syntheticDirectory(t)
	cfgPath := writeTestRootsConfig(t, stateDir, object{"path": bundleDir, "mode": "bundles", "max_depth": 8})

	// Create a real file containing literal U+FFFD on disk. An inventory entry
	// whose JSON spelled a lone surrogate (\udc80) must NOT resolve to this file.
	fffdPath := filepath.Join(bundleDir, "bad-\ufffd.txt")
	if err := os.WriteFile(fffdPath, []byte("different file\n"), 0600); err != nil {
		t.Fatal(err)
	}
	decoy := statPreviewMember(t, fffdPath, "bad-\ufffd.txt", "txt")

	const bundleID = "aa-0000000000000049"
	rawInv := fmt.Sprintf(`{
		"schema": %q,
		"state_dir": %q,
		"scan": {"started_at":"2026-11-22T10:00:00Z","completed_at":"2026-11-22T10:00:00Z","duration_seconds":0.1,"complete":true,"roots":[],"warnings":[]},
		"totals": {"files":1,"bytes":%d,"bundles":1,"protected_bundles":0},
		"bundles": [{
			"id": %q,
			"path": %q,
			"project": %q,
			"kind": "directory",
			"files": 1,
			"bytes": %d,
			"newest_mtime": "2026-11-22T10:00:00Z",
			"types": {"txt": 1},
			"git": {"tracked":0,"ignored":1,"untracked":0,"not_repo":0,"unknown":0},
			"protected": false,
			"protection_reasons": [],
			"complete": true,
			"metadata_digest": %q,
			"members": [{
				"path": "%s/bad-\udc80.txt",
				"relative_path": "bad-\udc80.txt",
				"type": "txt",
				"dev": %d,
				"ino": %d,
				"size": %d,
				"mtime_ns": %d
			}],
			"assessment": null,
			"decision": null,
			"review_state": "new"
		}]
	}`, InventorySchema, stateDir, decoy.size, bundleID, bundleDir, filepath.Dir(bundleDir), decoy.size, strings.Repeat("b", 64), bundleDir, decoy.dev, decoy.ino, decoy.size, decoy.mtimeNS)
	writeInventory(t, stateDir, []byte(rawInv))

	s := newTestPreviewService(t, stateDir, cfgPath)
	defer s.Close()
	if view := s.View(); view.Status != "ok" {
		t.Fatalf("inventory with lone surrogate member path broke View(): %+v", view)
	}
	if _, err := s.Preview(context.Background(), bundleID, 0, PreviewModeText); !errors.Is(err, ErrPreviewNotFound) {
		t.Fatalf("lone surrogate member path was not refused before opening U+FFFD file: %v", err)
	}
}

func TestPreviewTextTruncationUTF8BoundaryAndBinaryRefusal(t *testing.T) {
	if !previewLiveSupported {
		t.Skip("live preview requires atomic openat support")
	}
	stateDir := syntheticDirectory(t)
	bundleDir := syntheticDirectory(t)
	cfgPath := writeTestRootsConfig(t, stateDir, object{"path": bundleDir, "mode": "bundles", "max_depth": 8})

	writeFile := func(name string, data []byte, fileType string) previewFixtureMember {
		p := filepath.Join(bundleDir, name)
		if err := os.WriteFile(p, data, 0600); err != nil {
			t.Fatal(err)
		}
		return statPreviewMember(t, p, name, fileType)
	}

	var exact40 strings.Builder
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&exact40, "line-%02d\r\n", i)
	}
	var over40 strings.Builder
	for i := 1; i <= 45; i++ {
		fmt.Fprintf(&over40, "row-%02d\n", i)
	}

	// Build a >8 KiB file where a 4-byte UTF-8 rune ("😀" = F0 9F 98 80) straddles byte 8192.
	splitUTF8 := bytes.Repeat([]byte("a"), PreviewTextReadLimit-2)
	splitUTF8 = append(splitUTF8, []byte("😀trailing text\n")...)

	members := []previewFixtureMember{
		writeFile("empty.txt", nil, "txt"),                                       // 0
		writeFile("exact40.sh", []byte(exact40.String()), "sh"),                  // 1
		writeFile("over40.py", []byte(over40.String()), "py"),                    // 2
		writeFile("utf8-split.md", splitUTF8, "md"),                              // 3
		writeFile("nul.py", []byte("print('hi')\x00binary"), "py"),               // 4
		writeFile("invalid-utf8.log", []byte("ok\n\xff\xfe\nbad\n"), "log"),      // 5
		writeFile("page.html", []byte("<html><body>ok</body></html>\n"), "html"), // 6
		writeFile("pic.png", makePNGBytes(t, 8, 8, false, ""), "png"),            // 7
	}

	const bundleID = "aa-0000000000000051"
	writeCustomInventory(t, stateDir, []object{makeBundleObject(bundleID, bundleDir, false, members)})

	s := newTestPreviewService(t, stateDir, cfgPath)
	defer s.Close()

	// 0: empty
	res, err := s.Preview(context.Background(), bundleID, 0, PreviewModeText)
	if err != nil || res.Text == nil || res.Text.Schema != PreviewTextSchema || res.Text.LineCount != 0 || len(res.Text.Lines) != 0 || res.Text.Truncated || res.Text.TotalBytes != 0 {
		t.Fatalf("empty text preview mismatch: %+v err=%v", res.Text, err)
	}

	// 1: exact 40 lines with CRLF stripped, not truncated
	res, err = s.Preview(context.Background(), bundleID, 1, PreviewModeText)
	if err != nil || res.Text.LineCount != 40 || res.Text.Truncated || res.Text.Lines[0] != "line-01" || res.Text.Lines[39] != "line-40" {
		t.Fatalf("exact 40 lines mismatch: %+v err=%v", res.Text, err)
	}

	// 2: 45 lines truncated to 40
	res, err = s.Preview(context.Background(), bundleID, 2, PreviewModeText)
	if err != nil || res.Text.LineCount != 40 || !res.Text.Truncated || res.Text.Lines[39] != "row-40" || res.Text.TotalBytes != int64(over40.Len()) {
		t.Fatalf("over 40 lines mismatch: %+v err=%v", res.Text, err)
	}

	// 3: split multi-byte UTF-8 boundary at 8 KiB handled cleanly
	res, err = s.Preview(context.Background(), bundleID, 3, PreviewModeText)
	if err != nil || res.Text == nil || !res.Text.Truncated || res.Text.LineCount != 1 || len(res.Text.Lines[0]) != PreviewTextReadLimit-2 || res.Text.TotalBytes != int64(len(splitUTF8)) {
		t.Fatalf("utf8 boundary preview mismatch: %+v err=%v", res.Text, err)
	}

	// 4 & 5: NUL byte and invalid UTF-8 rejected as ErrPreviewBinary
	for _, idx := range []int{4, 5} {
		if _, err := s.Preview(context.Background(), bundleID, idx, PreviewModeText); !errors.Is(err, ErrPreviewBinary) {
			t.Fatalf("binary member %d expected ErrPreviewBinary, got %v", idx, err)
		}
	}

	// 6: .html served strictly as JSON text envelope
	res, err = s.Preview(context.Background(), bundleID, 6, PreviewModeText)
	if err != nil || res.ContentType != "application/json; charset=utf-8" || res.Text.Lines[0] != "<html><body>ok</body></html>" {
		t.Fatalf("html text preview mismatch: %+v err=%v", res, err)
	}

	// 7: .png refused for mode=text
	if _, err := s.Preview(context.Background(), bundleID, 7, PreviewModeText); !errors.Is(err, ErrPreviewUnsupported) {
		t.Fatalf("png text preview expected ErrPreviewUnsupported, got %v", err)
	}
}

func TestPreviewLRUEvictionGenerationFormatAndConcurrency(t *testing.T) {
	cache := newPreviewCache(100)
	gen1 := cache.generation()
	k1 := previewCacheKey{gen: gen1, dev: 1, ino: 1, expectedFormat: "png", mode: PreviewModeThumb}
	k2 := previewCacheKey{gen: gen1, dev: 1, ino: 2, expectedFormat: "png", mode: PreviewModeThumb}
	k3 := previewCacheKey{gen: gen1, dev: 1, ino: 3, expectedFormat: "png", mode: PreviewModeThumb}
	k1Jpeg := previewCacheKey{gen: gen1, dev: 1, ino: 1, expectedFormat: "jpeg", mode: PreviewModeThumb}

	cache.put(k1, bytes.Repeat([]byte("a"), 60), "image/png")
	cache.put(k2, bytes.Repeat([]byte("b"), 40), "image/png")
	// Format isolation: same inode/mode with different expectedFormat must miss.
	if _, _, ok := cache.get(k1Jpeg); ok {
		t.Fatal("cache entry crossed expectedFormat boundary")
	}
	// Touch k1 so k2 becomes least-recently-used.
	if data, ct, ok := cache.get(k1); !ok || ct != "image/png" || len(data) != 60 {
		t.Fatal("expected k1 cache hit")
	}
	// Mutating returned slice must not corrupt cached bytes.
	got1, _, _ := cache.get(k1)
	got1[0] = 'Z'
	got1Again, _, _ := cache.get(k1)
	if got1Again[0] != 'a' {
		t.Fatal("cache entry mutated through caller slice")
	}
	// Adding k3 (40 bytes) must evict k2 (40 bytes) while keeping k1 (60 bytes).
	cache.put(k3, bytes.Repeat([]byte("c"), 40), "image/png")
	if _, _, ok := cache.get(k2); ok {
		t.Fatal("expected k2 to be evicted")
	}
	if _, _, ok := cache.get(k1); !ok {
		t.Fatal("expected k1 to remain cached")
	}
	if items, used := cache.stats(); items != 2 || used != 100 {
		t.Fatalf("unexpected cache stats: items=%d used=%d", items, used)
	}

	// Generation guard: an in-flight decode from gen1 cannot repopulate after invalidate().
	cache.invalidate()
	if cache.put(k1, bytes.Repeat([]byte("z"), 40), "image/png") {
		t.Fatal("stale generation put unexpectedly returned true")
	}
	if items, used := cache.stats(); items != 0 || used != 0 {
		t.Fatalf("stale generation repopulated cache: items=%d used=%d", items, used)
	}
	if _, _, ok := cache.get(k1); ok {
		t.Fatal("stale generation key returned hit")
	}

	if !previewLiveSupported {
		return
	}

	// Concurrent preview calls + inventory invalidation + Close under -race.
	stateDir := syntheticDirectory(t)
	bundleDir := syntheticDirectory(t)
	cfgPath := writeTestRootsConfig(t, stateDir, object{"path": bundleDir, "mode": "bundles", "max_depth": 8})
	imgPath := filepath.Join(bundleDir, "race.png")
	if err := os.WriteFile(imgPath, makePNGBytes(t, 64, 64, false, ""), 0600); err != nil {
		t.Fatal(err)
	}
	m := statPreviewMember(t, imgPath, "race.png", "png")
	const bundleID = "aa-0000000000000061"
	writeCustomInventory(t, stateDir, []object{makeBundleObject(bundleID, bundleDir, false, []previewFixtureMember{m})})

	s := newTestPreviewService(t, stateDir, cfgPath)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 10 {
				res, err := s.Preview(context.Background(), bundleID, 0, PreviewModeThumb)
				if err != nil || len(res.Data) == 0 {
					t.Errorf("concurrent preview failed: %v", err)
				}
			}
		})
	}
	wg.Wait()
	if items, used := s.previewCache.stats(); items != 1 || used == 0 {
		t.Fatalf("expected 1 cached item, got items=%d used=%d", items, used)
	}

	// Removing inventory clears both memberIndex and previewCache.
	if err := os.Remove(filepath.Join(stateDir, "inventory.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Preview(context.Background(), bundleID, 0, PreviewModeThumb); !errors.Is(err, ErrPreviewNotFound) {
		t.Fatalf("expected not-found after inventory removal, got %v", err)
	}
	if items, used := s.previewCache.stats(); items != 0 || used != 0 {
		t.Fatalf("expected empty cache after invalidation, got items=%d used=%d", items, used)
	}

	// Restore inventory before exercising semaphore queue cancellation and policy revocation.
	writeCustomInventory(t, stateDir, []object{makeBundleObject(bundleID, bundleDir, false, []previewFixtureMember{m})})
	// Saturate decode semaphore so requests enter the semaphore queue.
	for range PreviewMaxConcurrentDecodes {
		s.previewSem <- struct{}{}
	}
	s.previewCache.invalidate()
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancelDone := make(chan error, 1)
	go func() {
		_, err := s.Preview(cancelCtx, bundleID, 0, PreviewModeThumb)
		cancelDone <- err
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-cancelDone:
		if !errors.Is(err, ErrPreviewNotFound) {
			t.Fatalf("cancelled queued preview expected ErrPreviewNotFound, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("queued preview did not cancel promptly on ctx.Done()")
	}

	// Queue a request while allowed, revoke roots.json while queued, then release semaphore.
	revokedDone := make(chan error, 1)
	go func() {
		_, err := s.Preview(context.Background(), bundleID, 0, PreviewModeThumb)
		revokedDone <- err
	}()
	time.Sleep(20 * time.Millisecond)
	writeTestRootsConfig(t, stateDir, object{"path": bundleDir, "mode": "protected", "max_depth": 8})
	for range PreviewMaxConcurrentDecodes {
		<-s.previewSem
	}
	select {
	case err := <-revokedDone:
		if !errors.Is(err, ErrPreviewNotFound) {
			t.Fatalf("queued preview resumed under revoked roots.json policy: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("queued preview did not finish after semaphore release")
	}
	// Restore roots.json, warm cache, then verify Close clears and prevents further previews.
	writeTestRootsConfig(t, stateDir, object{"path": bundleDir, "mode": "bundles", "max_depth": 8})
	if _, err := s.Preview(context.Background(), bundleID, 0, PreviewModeThumb); err != nil {
		t.Fatalf("reloaded preview failed: %v", err)
	}
	s.Close()
	if items, used := s.previewCache.stats(); items != 0 || used != 0 {
		t.Fatalf("Close did not clear preview cache: items=%d used=%d", items, used)
	}
	if _, err := s.Preview(context.Background(), bundleID, 0, PreviewModeThumb); !errors.Is(err, ErrPreviewNotFound) {
		t.Fatalf("closed service served preview: %v", err)
	}
}

func TestPreviewFixtureIsolation(t *testing.T) {
	decoyDir := syntheticDirectory(t)
	writeInventory(t, decoyDir, []byte("private decoy never read"))
	s := New(Config{Fixture: "healthy", StateDirectory: decoyDir})
	defer s.Close()

	// Valid fixture PNG preview works for thumb and image, including member index 25.
	for _, mode := range []PreviewMode{PreviewModeThumb, PreviewModeImage} {
		res, err := s.Preview(context.Background(), "aa-0000000000000001", 25, mode)
		if err != nil || res.ContentType != "image/png" || !bytes.HasPrefix(res.Data, []byte("\x89PNG\r\n\x1a\n")) {
			t.Fatalf("fixture %s preview invalid: err=%v ct=%s", mode, err, res.ContentType)
		}
	}
	// Reachable text preview on fixture sql-investigation bundle (including index 25).
	for _, idx := range []int{0, 25} {
		textRes, err := s.Preview(context.Background(), "aa-0000000000000002", idx, PreviewModeText)
		if err != nil || textRes.ContentType != "application/json; charset=utf-8" || textRes.Text == nil || textRes.Text.Schema != PreviewTextSchema || textRes.Text.LineCount == 0 {
			t.Fatalf("fixture sql text preview idx %d failed: %+v err=%v", idx, textRes.Text, err)
		}
	}
	// Raster request on fixture .sql returns ErrPreviewUnsupported.
	if _, err := s.Preview(context.Background(), "aa-0000000000000002", 0, PreviewModeThumb); !errors.Is(err, ErrPreviewUnsupported) {
		t.Fatalf("fixture sql thumb expected ErrPreviewUnsupported, got %v", err)
	}
	// Text request on fixture .png returns ErrPreviewUnsupported.
	if _, err := s.Preview(context.Background(), "aa-0000000000000001", 0, PreviewModeText); !errors.Is(err, ErrPreviewUnsupported) {
		t.Fatalf("fixture png text expected ErrPreviewUnsupported, got %v", err)
	}
	// Protected fixture bundle returns ErrPreviewNotFound.
	if _, err := s.Preview(context.Background(), "aa-0000000000000003", 0, PreviewModeThumb); !errors.Is(err, ErrPreviewNotFound) {
		t.Fatalf("protected fixture bundle not refused: %v", err)
	}
	// Out-of-range member index returns ErrPreviewNotFound.
	if _, err := s.Preview(context.Background(), "aa-0000000000000001", 26, PreviewModeThumb); !errors.Is(err, ErrPreviewNotFound) {
		t.Fatalf("out-of-range fixture member not refused: %v", err)
	}
}
