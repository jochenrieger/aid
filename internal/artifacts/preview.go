package artifacts

import (
	"bytes"
	"container/list"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"path"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/pathmatch"
)

type PreviewMode string

const (
	PreviewModeThumb PreviewMode = "thumb"
	PreviewModeImage PreviewMode = "image"
	PreviewModeText  PreviewMode = "text"
)

const (
	PreviewTextSchema           = "aid.artifact-preview-text/v1"
	PreviewImageReadLimit       = 16 << 20
	PreviewThumbMaxEdge         = 480
	PreviewThumbOutputLimit     = 256 << 10
	PreviewImageOutputLimit     = 4 << 20
	PreviewMaxImagePixels       = 16_000_000
	PreviewMaxImageEdge         = 8192
	PreviewMaxDecodedBytes      = 64 << 20
	PreviewMaxConcurrentDecodes = 2
	PreviewTextReadLimit        = 8 << 10
	PreviewTextMaxLines         = 40
	PreviewCacheLimit           = 16 << 20
)

var (
	ErrPreviewNotFound     = errors.New("preview-not-found")
	ErrPreviewChanged      = errors.New("preview-changed")
	ErrPreviewTooLarge     = errors.New("preview-too-large")
	ErrPreviewUnsupported  = errors.New("preview-unsupported")
	ErrPreviewBinary       = errors.New("preview-binary")
	errOutputLimitExceeded = errors.New("preview-output-limit-exceeded")
)

type PreviewText struct {
	Schema     string   `json:"schema"`
	Lines      []string `json:"lines"`
	Truncated  bool     `json:"truncated"`
	TotalBytes int64    `json:"totalBytes"`
	LineCount  int      `json:"lineCount"`
}

type PreviewResult struct {
	ContentType string
	Data        []byte
	Text        *PreviewText
}

var (
	sensitiveExactNames = []string{
		".ssh", ".aws", ".gnupg", ".config", ".keychain",
		"settings.json", "auth.json",
		".netrc", ".npmrc", ".pypirc",
	}
	sensitivePrefixes = []string{
		".env", "credentials", "id_rsa", "id_ed25519",
	}
	sensitiveSuffixes = []string{
		".pem", ".key", ".p12", ".pfx", ".kdbx", ".cookies",
	}
	// Only raster formats with a full stdlib decoder are enabled so every
	// served image is decoded, verified, dimension-bounded, and freshly
	// re-encoded (stripping metadata; no raw pass-through bytes).
	previewRasterExts = map[string]string{
		".png":  "png",
		".jpg":  "jpeg",
		".jpeg": "jpeg",
		".gif":  "gif",
	}
	previewTextExts = map[string]bool{
		".sh": true, ".bash": true, ".zsh": true, ".py": true,
		".js": true, ".mjs": true, ".cjs": true, ".ts": true, ".mts": true,
		".go": true, ".sql": true, ".log": true, ".txt": true, ".md": true,
		".json": true, ".jsonl": true, ".yaml": true, ".yml": true,
		".toml": true, ".css": true, ".html": true,
	}
)

// ValidBundleID reports whether id is a safe single-segment bundle identifier.
func ValidBundleID(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		isAlnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if i == 0 {
			if !isAlnum {
				return false
			}
			continue
		}
		if !isAlnum && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

func isSensitiveSegment(seg string) bool {
	if seg == "" {
		return false
	}
	lower := strings.ToLower(seg)
	for _, name := range sensitiveExactNames {
		if lower == name || strings.EqualFold(seg, name) || pathmatch.Equal(seg, name) {
			return true
		}
	}
	for _, prefix := range sensitivePrefixes {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
		if len(seg) >= len(prefix) && (strings.EqualFold(seg[:len(prefix)], prefix) || pathmatch.Equal(seg[:len(prefix)], prefix)) {
			return true
		}
	}
	for _, suffix := range sensitiveSuffixes {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
		if len(seg) >= len(suffix) && (strings.EqualFold(seg[len(seg)-len(suffix):], suffix) || pathmatch.Equal(seg[len(seg)-len(suffix):], suffix)) {
			return true
		}
	}
	if strings.Contains(lower, "token") || strings.Contains(lower, "secret") {
		return true
	}
	return false
}

func isCleanAbsolutePOSIX(p string) bool {
	if p == "" || !utf8.ValidString(p) || strings.ContainsRune(p, 0) {
		return false
	}
	if !strings.HasPrefix(p, "/") || p == "/" || path.Clean(p) != p {
		return false
	}
	segs := strings.Split(strings.TrimPrefix(p, "/"), "/")
	if len(segs) == 0 {
		return false
	}
	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." || isSensitiveSegment(seg) {
			return false
		}
	}
	return true
}

// validateMemberPath verifies that the indexed member path, bundle path, and
// relative path are clean, free of traversal/surrogates/sensitive segments,
// and mutually consistent for the bundle's kind.
func validateMemberPath(member indexedMember) (string, bool) {
	if member.nonPreviewablePath || member.bundleProtected || member.bundleKind == "protected" {
		return "", false
	}
	if !isCleanAbsolutePOSIX(member.path) || !isCleanAbsolutePOSIX(member.bundlePath) {
		return "", false
	}
	rel := member.relativePath
	if rel == "" || !utf8.ValidString(rel) || strings.ContainsRune(rel, 0) || strings.ContainsRune(rel, '\\') || strings.HasPrefix(rel, "/") {
		return "", false
	}
	if path.Clean(rel) != rel || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", false
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." || isSensitiveSegment(seg) {
			return "", false
		}
	}
	switch member.bundleKind {
	case "files":
		if member.path != member.bundlePath || strings.Contains(rel, "/") || rel != path.Base(member.bundlePath) {
			return "", false
		}
	case "directory", "file-group":
		if path.Join(member.bundlePath, rel) != member.path {
			return "", false
		}
	default:
		return "", false
	}
	return path.Base(member.path), true
}

type resolvedPreviewTarget struct {
	member      indexedMember
	leaf        string
	matchedRoot previewRoot
	policy      previewRootPolicy
	gen         uint64
}

func (s *Service) resolvePreviewTarget(bundleID string, memberIndex int, currentUID uint32) (resolvedPreviewTarget, error) {
	s.readMu.Lock()
	if s.config.Fixture == "" && s.config.StateDirectory != "" {
		s.load(s.currentTime())
	}
	var policy previewRootPolicy
	if s.config.Fixture == "" {
		policy = s.loadPreviewRoots(currentUID)
	}
	status := s.status
	var member indexedMember
	var found bool
	if status == "ok" && s.memberIndex != nil {
		if members := s.memberIndex[bundleID]; memberIndex >= 0 && memberIndex < len(members) {
			member = members[memberIndex]
			found = true
		}
	}
	var gen uint64
	if s.previewCache != nil {
		gen = s.previewCache.generation()
	}
	s.readMu.Unlock()

	if !found || member.bundleProtected {
		return resolvedPreviewTarget{}, ErrPreviewNotFound
	}
	leaf, ok := validateMemberPath(member)
	if !ok {
		return resolvedPreviewTarget{}, ErrPreviewNotFound
	}
	var matchedRoot previewRoot
	if s.config.Fixture == "" {
		matchedRoot, ok = policy.matchMember(member)
		if !ok {
			return resolvedPreviewTarget{}, ErrPreviewNotFound
		}
	}
	return resolvedPreviewTarget{
		member:      member,
		leaf:        leaf,
		matchedRoot: matchedRoot,
		policy:      policy,
		gen:         gen,
	}, nil
}

// Preview serves a bounded read-only image or UTF-8 text preview for one
// indexed member of the currently loaded inventory.
func (s *Service) Preview(ctx context.Context, bundleID string, memberIndex int, mode PreviewMode) (PreviewResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil || !ValidBundleID(bundleID) || memberIndex < 0 {
		return PreviewResult{}, ErrPreviewNotFound
	}
	if mode != PreviewModeThumb && mode != PreviewModeImage && mode != PreviewModeText {
		return PreviewResult{}, ErrPreviewUnsupported
	}
	if s.isClosed() {
		return PreviewResult{}, ErrPreviewNotFound
	}

	currentUID := s.currentUID()
	target, err := s.resolvePreviewTarget(bundleID, memberIndex, currentUID)
	if err != nil {
		return PreviewResult{}, err
	}

	ext := strings.ToLower(path.Ext(target.leaf))
	if mode == PreviewModeText {
		if !previewTextExts[ext] {
			return PreviewResult{}, ErrPreviewUnsupported
		}
		if s.config.Fixture != "" {
			return PreviewResult{
				ContentType: "application/json; charset=utf-8",
				Text:        fixturePreviewText(target.member),
			}, nil
		}
		return s.previewLiveText(target, currentUID)
	}

	expectedFormat, allowed := previewRasterExts[ext]
	if !allowed {
		return PreviewResult{}, ErrPreviewUnsupported
	}
	if s.config.Fixture != "" {
		return PreviewResult{
			ContentType: "image/png",
			Data:        fixturePreviewPNG(bundleID, memberIndex, mode),
		}, nil
	}
	return s.previewLiveImage(ctx, bundleID, memberIndex, target, currentUID, expectedFormat, mode)
}

func (s *Service) previewLiveText(target resolvedPreviewTarget, currentUID uint32) (PreviewResult, error) {
	file, info, err := openVerifiedMember(target.member, target.matchedRoot, target.policy, currentUID)
	if err != nil {
		return PreviewResult{}, err
	}
	raw, readErr := io.ReadAll(io.LimitReader(file, PreviewTextReadLimit+1))
	unchangedErr := verifyOpenFileUnchanged(file, target.member, currentUID)
	_ = file.Close()
	if readErr != nil {
		return PreviewResult{}, ErrPreviewNotFound
	}
	if unchangedErr != nil {
		return PreviewResult{}, unchangedErr
	}

	text, err := buildTextPreview(raw, info.Size())
	if err != nil {
		return PreviewResult{}, err
	}
	return PreviewResult{
		ContentType: "application/json; charset=utf-8",
		Text:        text,
	}, nil
}

func (s *Service) previewLiveImage(ctx context.Context, bundleID string, memberIndex int, target resolvedPreviewTarget, currentUID uint32, expectedFormat string, mode PreviewMode) (PreviewResult, error) {
	// Fast cache-hit check: open, verify identity, immediately close FD so no
	// descriptor is ever held while waiting for semaphore admission.
	key := previewCacheKey{
		gen:            target.gen,
		dev:            target.member.dev,
		ino:            target.member.ino,
		mtimeNS:        target.member.mtimeNS,
		size:           target.member.size,
		expectedFormat: expectedFormat,
		mode:           mode,
	}
	if s.previewCache != nil {
		if data, contentType, hit := s.previewCache.get(key); hit {
			file, _, err := openVerifiedMember(target.member, target.matchedRoot, target.policy, currentUID)
			if err != nil {
				return PreviewResult{}, err
			}
			_ = file.Close()
			if s.isClosed() || s.previewCache.generation() != target.gen {
				return PreviewResult{}, ErrPreviewNotFound
			}
			return PreviewResult{ContentType: contentType, Data: data}, nil
		}
	}

	if s.previewSem != nil {
		select {
		case s.previewSem <- struct{}{}:
			defer func() { <-s.previewSem }()
		case <-ctx.Done():
			return PreviewResult{}, ErrPreviewNotFound
		case <-s.closedCh:
			return PreviewResult{}, ErrPreviewNotFound
		}
	}
	if ctx.Err() != nil || s.isClosed() {
		return PreviewResult{}, ErrPreviewNotFound
	}

	// Re-resolve inventory and roots.json policy after semaphore admission so
	// a queued request never resumes under a superseded or revoked policy.
	currentUID = s.currentUID()
	fresh, err := s.resolvePreviewTarget(bundleID, memberIndex, currentUID)
	if err != nil {
		return PreviewResult{}, err
	}
	ext := strings.ToLower(path.Ext(fresh.leaf))
	freshFormat, allowed := previewRasterExts[ext]
	if !allowed {
		return PreviewResult{}, ErrPreviewUnsupported
	}
	freshKey := previewCacheKey{
		gen:            fresh.gen,
		dev:            fresh.member.dev,
		ino:            fresh.member.ino,
		mtimeNS:        fresh.member.mtimeNS,
		size:           fresh.member.size,
		expectedFormat: freshFormat,
		mode:           mode,
	}

	file, info, err := openVerifiedMember(fresh.member, fresh.matchedRoot, fresh.policy, currentUID)
	if err != nil {
		return PreviewResult{}, err
	}
	if s.previewCache != nil {
		if data, contentType, hit := s.previewCache.get(freshKey); hit {
			_ = file.Close()
			if s.isClosed() || s.previewCache.generation() != fresh.gen {
				return PreviewResult{}, ErrPreviewNotFound
			}
			return PreviewResult{ContentType: contentType, Data: data}, nil
		}
	}
	if info.Size() > PreviewImageReadLimit {
		_ = file.Close()
		return PreviewResult{}, ErrPreviewTooLarge
	}
	raw, readErr := io.ReadAll(io.LimitReader(file, PreviewImageReadLimit+1))
	unchangedErr := verifyOpenFileUnchanged(file, fresh.member, currentUID)
	_ = file.Close()
	if readErr != nil {
		return PreviewResult{}, ErrPreviewNotFound
	}
	if len(raw) > PreviewImageReadLimit {
		return PreviewResult{}, ErrPreviewTooLarge
	}
	if unchangedErr != nil {
		return PreviewResult{}, unchangedErr
	}

	data, contentType, err := renderRasterPreview(raw, freshFormat, mode)
	if err != nil {
		return PreviewResult{}, err
	}
	if ctx.Err() != nil || s.isClosed() {
		return PreviewResult{}, ErrPreviewNotFound
	}

	// Re-verify on-disk inventory and roots.json after decode so a revocation
	// or reload during decode cannot return bytes under a superseded policy.
	rechecked, err := s.resolvePreviewTarget(bundleID, memberIndex, currentUID)
	if err != nil || rechecked.gen != fresh.gen || rechecked.member != fresh.member {
		return PreviewResult{}, ErrPreviewNotFound
	}
	if s.previewCache != nil {
		if !s.previewCache.put(freshKey, data, contentType) {
			return PreviewResult{}, ErrPreviewNotFound
		}
	}
	return PreviewResult{ContentType: contentType, Data: data}, nil
}

func buildTextPreview(raw []byte, totalBytes int64) (*PreviewText, error) {
	truncatedByBytes := len(raw) > PreviewTextReadLimit
	buf := raw
	if truncatedByBytes {
		buf = trimIncompleteTrailingUTF8(buf[:PreviewTextReadLimit])
	}
	if bytes.IndexByte(buf, 0) >= 0 || !utf8.Valid(buf) {
		return nil, ErrPreviewBinary
	}

	lines := []string{}
	truncated := truncatedByBytes
	if len(buf) > 0 {
		content := string(buf)
		if strings.HasSuffix(content, "\n") {
			content = content[:len(content)-1]
		}
		parts := strings.Split(content, "\n")
		if len(parts) > PreviewTextMaxLines {
			parts = parts[:PreviewTextMaxLines]
			truncated = true
		}
		lines = make([]string, len(parts))
		for i, line := range parts {
			lines[i] = strings.ReplaceAll(line, "\r", "")
		}
	}
	return &PreviewText{
		Schema:     PreviewTextSchema,
		Lines:      lines,
		Truncated:  truncated,
		TotalBytes: totalBytes,
		LineCount:  len(lines),
	}, nil
}

func trimIncompleteTrailingUTF8(b []byte) []byte {
	if len(b) == 0 || utf8.Valid(b) {
		return b
	}
	maxTrim := min(len(b), utf8.UTFMax-1)
	for cut := 1; cut <= maxTrim; cut++ {
		prefix := b[:len(b)-cut]
		if utf8.Valid(prefix) {
			if isPartialUTF8Sequence(b[len(b)-cut:]) {
				return prefix
			}
			break
		}
	}
	return b
}

func isPartialUTF8Sequence(tail []byte) bool {
	if len(tail) == 0 || len(tail) >= utf8.UTFMax {
		return false
	}
	b0 := tail[0]
	var wantLen int
	switch {
	case b0 >= 0xC2 && b0 <= 0xDF:
		wantLen = 2
	case b0 >= 0xE0 && b0 <= 0xEF:
		wantLen = 3
	case b0 >= 0xF0 && b0 <= 0xF4:
		wantLen = 4
	default:
		return false
	}
	if len(tail) >= wantLen {
		return false
	}
	for i := 1; i < len(tail); i++ {
		if tail[i] < 0x80 || tail[i] > 0xBF {
			return false
		}
	}
	if len(tail) >= 2 {
		b1 := tail[1]
		if (b0 == 0xE0 && b1 < 0xA0) || (b0 == 0xED && b1 >= 0xA0) || (b0 == 0xF0 && b1 < 0x90) || (b0 == 0xF4 && b1 >= 0x90) {
			return false
		}
	}
	return true
}

func bytesPerDecodedPixel(model color.Model) int64 {
	switch model {
	case color.RGBA64Model, color.NRGBA64Model:
		return 8
	case color.NYCbCrAModel:
		return 5
	case color.RGBAModel, color.NRGBAModel, color.YCbCrModel, color.CMYKModel:
		return 4
	case color.Gray16Model, color.Alpha16Model:
		return 2
	case color.GrayModel, color.AlphaModel:
		return 1
	default:
		if _, ok := model.(color.Palette); ok {
			return 1
		}
		return 8
	}
}

func withinImageDecodeLimits(w, h int, model color.Model) bool {
	if w <= 0 || h <= 0 || w > PreviewMaxImageEdge || h > PreviewMaxImageEdge {
		return false
	}
	pixels := int64(w) * int64(h)
	if pixels > PreviewMaxImagePixels {
		return false
	}
	return pixels*bytesPerDecodedPixel(model) <= PreviewMaxDecodedBytes
}

// validatePNGDecodeBudget inspects the PNG IHDR chunk before calling
// png.Decode so worst-case Go decoder allocations (including grayscale+tRNS
// 4x expansion to NRGBA/NRGBA64, Adam7 interlaced pass image allocation, and
// row filter scratch buffers) stay within PreviewMaxDecodedBytes.
func validatePNGDecodeBudget(raw []byte, cfg image.Config) bool {
	if len(raw) < 33 || string(raw[12:16]) != "IHDR" {
		return false
	}
	ihdrLen := binary.BigEndian.Uint32(raw[8:12])
	if ihdrLen != 13 {
		return false
	}
	ihdr := raw[16:29]
	w := int(binary.BigEndian.Uint32(ihdr[0:4]))
	h := int(binary.BigEndian.Uint32(ihdr[4:8]))
	bitDepth := ihdr[8]
	colorType := ihdr[9]
	interlace := ihdr[12]
	if w <= 0 || h <= 0 || w != cfg.Width || h != cfg.Height {
		return false
	}
	if interlace != 0 && interlace != 1 {
		return false
	}
	var bpp int64
	switch colorType {
	case 3: // Paletted stays 1 byte/pixel even with tRNS.
		if bitDepth != 1 && bitDepth != 2 && bitDepth != 4 && bitDepth != 8 {
			return false
		}
		bpp = 1
	case 0, 2, 4, 6:
		switch bitDepth {
		case 1, 2, 4, 8:
			// Conservatively count 4 Bpp so grayscale + tRNS expansion to
			// *image.NRGBA is always budgeted before decoding.
			bpp = 4
		case 16:
			// Conservatively count 8 Bpp so 16-bit grayscale + tRNS expansion
			// to *image.NRGBA64 is always budgeted before decoding.
			bpp = 8
		default:
			return false
		}
	default:
		return false
	}
	const pngInflaterOverhead = 64 << 10 // covers flate 32 KiB history window and reader structs
	fullBytes := int64(w) * int64(h) * bpp
	scanlineBytes := 2 * (1 + int64(w)*bpp)
	totalBytes := fullBytes + scanlineBytes + pngInflaterOverhead
	if interlace == 1 {
		// Adam7 allocates a separate pass image alongside the full image.
		totalBytes += fullBytes
	}
	return totalBytes <= PreviewMaxDecodedBytes
}

// validateJPEGDecodeBudget inspects JPEG SOF markers before calling
// jpeg.Decode so peak Go decoder memory (padded component planes including
// flex-mode 3 full planes for nonstandard sampling, conservative 4*w*h
// RGBA/CMYK conversion target regardless of APP14 position/length, and
// progressive SOF2 256-byte coefficient blocks) stays within
// PreviewMaxDecodedBytes.
func validateJPEGDecodeBudget(raw []byte, cfg image.Config) bool {
	if len(raw) < 4 || raw[0] != 0xff || raw[1] != 0xd8 {
		return false
	}
	i := 2
	for i < len(raw) {
		if raw[i] != 0xff {
			return false
		}
		for i < len(raw) && raw[i] == 0xff {
			i++
		}
		if i >= len(raw) {
			return false
		}
		marker := raw[i]
		i++
		if marker == 0x00 || marker == 0xd9 || marker == 0xda { // Stuffed byte, EOI, or SOS before SOF
			return false
		}
		if marker == 0x01 || (marker >= 0xd0 && marker <= 0xd8) {
			continue
		}
		if i+2 > len(raw) {
			return false
		}
		segLen := int(binary.BigEndian.Uint16(raw[i : i+2]))
		if segLen < 2 || i+segLen > len(raw) {
			return false
		}
		seg := raw[i+2 : i+segLen]
		i += segLen

		switch marker {
		case 0xc0, 0xc1, 0xc2: // Baseline, extended sequential, or progressive DCT
			if len(seg) < 6 {
				return false
			}
			h := int(binary.BigEndian.Uint16(seg[1:3]))
			w := int(binary.BigEndian.Uint16(seg[3:5]))
			nComp := int(seg[5])
			if w <= 0 || h <= 0 || w != cfg.Width || h != cfg.Height {
				return false
			}
			if (nComp != 1 && nComp != 3 && nComp != 4) || len(seg) != 6+nComp*3 {
				return false
			}
			var hs [4]int
			var vs [4]int
			maxH, maxV := 1, 1
			for c := range nComp {
				sf := seg[6+c*3+1]
				ch := int(sf >> 4)
				cv := int(sf & 0x0f)
				if ch < 1 || ch > 4 || cv < 1 || cv > 4 {
					return false
				}
				hs[c], vs[c] = ch, cv
				if nComp == 1 {
					hs[0], vs[0] = 1, 1
				}
				if hs[c] > maxH {
					maxH = hs[c]
				}
				if vs[c] > maxV {
					maxV = vs[c]
				}
			}
			mxx := (int64(w) + int64(8*maxH) - 1) / int64(8*maxH)
			myy := (int64(h) + int64(8*maxV) - 1) / int64(8*maxV)
			paddedW := int64(8*maxH) * mxx
			paddedH := int64(8*maxV) * myy

			var planeBytes int64
			if nComp == 1 {
				planeBytes = paddedW * paddedH
			} else {
				// Mirror Go's image/jpeg makeImg: nonstandard sampling uses
				// flex mode with 3 full padded planes (YCbCr 4:4:4).
				flex := hs[1] != hs[2] || vs[1] != vs[2] || maxH != hs[0] || maxV != vs[0] ||
					maxH%hs[1] != 0 || maxV%vs[1] != 0
				if !flex {
					hRatio := maxH / hs[1]
					vRatio := maxV / vs[1]
					switch hRatio<<4 | vRatio {
					case 0x11, 0x12, 0x21, 0x22, 0x41, 0x42:
						cw := paddedW / int64(hRatio)
						ch := paddedH / int64(vRatio)
						planeBytes = paddedW*paddedH + 2*cw*ch
					default:
						flex = true
					}
				}
				if flex {
					planeBytes = 3 * paddedW * paddedH
				}
				if nComp == 4 {
					planeBytes += (8 * int64(hs[3]) * mxx) * (8 * int64(vs[3]) * myy)
				}
			}

			var coeffBytes int64
			if marker == 0xc2 {
				for c := range nComp {
					bx := mxx * int64(hs[c])
					by := myy * int64(vs[c])
					coeffBytes += bx * by * 256
					if coeffBytes > PreviewMaxDecodedBytes {
						return false
					}
				}
			}

			// Always budget the 4*w*h RGB/CMYK conversion target for 3- and
			// 4-component JPEGs so late or extended APP14 markers can never
			// push peak memory past PreviewMaxDecodedBytes.
			var convertBytes int64
			if nComp >= 3 {
				convertBytes = int64(w) * int64(h) * 4
			}
			return coeffBytes+planeBytes+convertBytes <= PreviewMaxDecodedBytes
		case 0xc3, 0xc5, 0xc6, 0xc7, 0xc9, 0xca, 0xcb, 0xcd, 0xce, 0xcf:
			// Unsupported / arithmetic / lossless SOF variants.
			return false
		}
	}
	return false
}

func renderRasterPreview(raw []byte, expectedFormat string, mode PreviewMode) ([]byte, string, error) {
	if len(raw) == 0 {
		return nil, "", ErrPreviewUnsupported
	}
	if !matchesRasterMagic(raw, expectedFormat) {
		return nil, "", ErrPreviewUnsupported
	}

	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || format != expectedFormat {
		return nil, "", ErrPreviewUnsupported
	}
	if !withinImageDecodeLimits(cfg.Width, cfg.Height, cfg.ColorModel) {
		return nil, "", ErrPreviewUnsupported
	}
	if expectedFormat == "png" && !validatePNGDecodeBudget(raw, cfg) {
		return nil, "", ErrPreviewUnsupported
	}
	if expectedFormat == "jpeg" && !validateJPEGDecodeBudget(raw, cfg) {
		return nil, "", ErrPreviewUnsupported
	}

	var img image.Image
	switch expectedFormat {
	case "png":
		img, err = png.Decode(bytes.NewReader(raw))
	case "jpeg":
		img, err = jpeg.Decode(bytes.NewReader(raw))
	case "gif":
		img, err = gif.Decode(bytes.NewReader(raw))
	default:
		return nil, "", ErrPreviewUnsupported
	}
	if err != nil {
		return nil, "", ErrPreviewUnsupported
	}
	bounds := img.Bounds()
	if !withinImageDecodeLimits(bounds.Dx(), bounds.Dy(), img.ColorModel()) {
		return nil, "", ErrPreviewUnsupported
	}

	if mode == PreviewModeThumb {
		return encodeThumbnail(img)
	}
	return encodeFullImage(img, expectedFormat)
}

func matchesRasterMagic(raw []byte, expectedFormat string) bool {
	detected := http.DetectContentType(raw)
	switch expectedFormat {
	case "png":
		return bytes.HasPrefix(raw, []byte("\x89PNG\r\n\x1a\n")) && detected == "image/png"
	case "jpeg":
		return bytes.HasPrefix(raw, []byte{0xff, 0xd8, 0xff}) && detected == "image/jpeg"
	case "gif":
		return (bytes.HasPrefix(raw, []byte("GIF87a")) || bytes.HasPrefix(raw, []byte("GIF89a"))) && detected == "image/gif"
	default:
		return false
	}
}

// limitedBuffer caps retained output bytes at limit and immediately drops its
// backing allocation when limit is exceeded. Note that png.Encode and
// gif.Encode stop on the first writer error, while Go's stdlib jpeg.Encode
// finishes its pixel-capped scan loop without allocating past limit.
type limitedBuffer struct {
	buf      bytes.Buffer
	limit    int
	exceeded bool
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if l.exceeded || l.buf.Len()+len(p) > l.limit {
		l.exceeded = true
		l.buf = bytes.Buffer{}
		return 0, errOutputLimitExceeded
	}
	return l.buf.Write(p)
}

func isOpaqueImage(src image.Image) bool {
	type opaquer interface {
		Opaque() bool
	}
	if o, ok := src.(opaquer); ok {
		return o.Opaque()
	}
	return false
}

func encodeThumbnail(src image.Image) ([]byte, string, error) {
	scaled := downscaleImage(src, PreviewThumbMaxEdge)
	pngOut := limitedBuffer{limit: PreviewThumbOutputLimit}
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&pngOut, scaled); err == nil {
		return pngOut.buf.Bytes(), "image/png", nil
	}

	jpgSrc := scaled
	if !isOpaqueImage(scaled) {
		jpgSrc = flattenOpaque(scaled)
	}
	for _, quality := range []int{82, 65, 50} {
		jpgOut := limitedBuffer{limit: PreviewThumbOutputLimit}
		if err := jpeg.Encode(&jpgOut, jpgSrc, &jpeg.Options{Quality: quality}); err == nil {
			return jpgOut.buf.Bytes(), "image/jpeg", nil
		}
	}
	return nil, "", ErrPreviewTooLarge
}

func encodeFullImage(src image.Image, expectedFormat string) ([]byte, string, error) {
	out := limitedBuffer{limit: PreviewImageOutputLimit}
	var contentType string
	var err error
	switch expectedFormat {
	case "png":
		err = png.Encode(&out, src)
		contentType = "image/png"
	case "jpeg":
		jpgSrc := src
		if !isOpaqueImage(src) {
			jpgSrc = flattenOpaque(src)
		}
		err = jpeg.Encode(&out, jpgSrc, &jpeg.Options{Quality: 85})
		contentType = "image/jpeg"
	case "gif":
		err = gif.Encode(&out, src, nil)
		contentType = "image/gif"
	default:
		return nil, "", ErrPreviewUnsupported
	}
	if errors.Is(err, errOutputLimitExceeded) {
		return nil, "", ErrPreviewTooLarge
	}
	if err != nil {
		return nil, "", ErrPreviewUnsupported
	}
	return out.buf.Bytes(), contentType, nil
}

// downscaleImage scales src down to fit within maxEdge on its longest edge
// using box-area averaging. Images already within maxEdge are returned as-is.
func downscaleImage(src image.Image, maxEdge int) image.Image {
	b := src.Bounds()
	srcW, srcH := b.Dx(), b.Dy()
	if srcW <= maxEdge && srcH <= maxEdge {
		return src
	}
	var dstW, dstH int
	if srcW >= srcH {
		dstW = maxEdge
		dstH = max(1, (srcH*maxEdge+srcW/2)/srcW)
	} else {
		dstH = maxEdge
		dstW = max(1, (srcW*maxEdge+srcH/2)/srcH)
	}
	dst := image.NewNRGBA(image.Rect(0, 0, dstW, dstH))
	for dy := range dstH {
		sy0 := b.Min.Y + (dy*srcH)/dstH
		sy1 := b.Min.Y + ((dy+1)*srcH+dstH-1)/dstH
		if sy1 <= sy0 {
			sy1 = sy0 + 1
		}
		if sy1 > b.Max.Y {
			sy1 = b.Max.Y
		}
		for dx := range dstW {
			sx0 := b.Min.X + (dx*srcW)/dstW
			sx1 := b.Min.X + ((dx+1)*srcW+dstW-1)/dstW
			if sx1 <= sx0 {
				sx1 = sx0 + 1
			}
			if sx1 > b.Max.X {
				sx1 = b.Max.X
			}
			var sumR, sumG, sumB, sumA, count uint64
			for sy := sy0; sy < sy1; sy++ {
				for sx := sx0; sx < sx1; sx++ {
					r, g, bl, a := src.At(sx, sy).RGBA()
					sumR += uint64(r)
					sumG += uint64(g)
					sumB += uint64(bl)
					sumA += uint64(a)
					count++
				}
			}
			avgA := sumA / count
			var r8, g8, b8 uint8
			a8 := uint8(avgA >> 8)
			if avgA > 0 {
				r8 = uint8(min(255, ((sumR/count)*0xffff/avgA)>>8))
				g8 = uint8(min(255, ((sumG/count)*0xffff/avgA)>>8))
				b8 = uint8(min(255, ((sumB/count)*0xffff/avgA)>>8))
			}
			dst.SetNRGBA(dx, dy, color.NRGBA{R: r8, G: g8, B: b8, A: a8})
		}
	}
	return dst
}

func flattenOpaque(src image.Image) *image.RGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			r, g, bl, a := src.At(b.Min.X+x, b.Min.Y+y).RGBA()
			invA := 0xffff - a
			outR := uint8((r + invA) >> 8)
			outG := uint8((g + invA) >> 8)
			outB := uint8((bl + invA) >> 8)
			dst.SetRGBA(x, y, color.RGBA{R: outR, G: outG, B: outB, A: 255})
		}
	}
	return dst
}

type previewCacheKey struct {
	gen            uint64
	dev            uint64
	ino            uint64
	mtimeNS        int64
	size           int64
	expectedFormat string
	mode           PreviewMode
}

type previewCacheEntry struct {
	key         previewCacheKey
	data        []byte
	contentType string
}

type previewCache struct {
	mu      sync.Mutex
	gen     uint64
	limit   int
	used    int
	closed  bool
	entries map[previewCacheKey]*list.Element
	order   *list.List
}

func newPreviewCache(limit int) *previewCache {
	return &previewCache{
		gen:     1,
		limit:   limit,
		entries: make(map[previewCacheKey]*list.Element),
		order:   list.New(),
	}
}

func (c *previewCache) generation() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gen
}

func (c *previewCache) get(key previewCacheKey) ([]byte, string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || key.gen != c.gen {
		return nil, "", false
	}
	el, ok := c.entries[key]
	if !ok {
		return nil, "", false
	}
	c.order.MoveToFront(el)
	entry := el.Value.(*previewCacheEntry)
	return bytes.Clone(entry.data), entry.contentType, true
}

func (c *previewCache) put(key previewCacheKey, data []byte, contentType string) bool {
	if len(data) == 0 {
		return false
	}
	var stored []byte
	if len(data) <= c.limit {
		stored = bytes.Clone(data)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || key.gen != c.gen {
		return false
	}
	if stored == nil {
		return true
	}
	if el, ok := c.entries[key]; ok {
		entry := el.Value.(*previewCacheEntry)
		c.used -= len(entry.data)
		entry.data = stored
		entry.contentType = contentType
		c.used += len(stored)
		c.order.MoveToFront(el)
	} else {
		entry := &previewCacheEntry{key: key, data: stored, contentType: contentType}
		el := c.order.PushFront(entry)
		c.entries[key] = el
		c.used += len(stored)
	}
	for c.used > c.limit {
		oldest := c.order.Back()
		if oldest == nil {
			break
		}
		entry := oldest.Value.(*previewCacheEntry)
		c.order.Remove(oldest)
		delete(c.entries, entry.key)
		c.used -= len(entry.data)
	}
	return true
}

func (c *previewCache) invalidate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	c.entries = make(map[previewCacheKey]*list.Element)
	c.order.Init()
	c.used = 0
}

func (c *previewCache) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	c.gen++
	c.entries = make(map[previewCacheKey]*list.Element)
	c.order.Init()
	c.used = 0
}

func (c *previewCache) stats() (items int, used int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries), c.used
}
