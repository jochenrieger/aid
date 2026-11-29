package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/artifacts"
	"github.com/jochenrieger/aid/internal/artifactscan"
	"github.com/jochenrieger/aid/internal/names"
)

func (h *Handler) serveArtifactsConfig(w http.ResponseWriter, r *http.Request) {
	if h.config.Artifacts == nil {
		reason := artifacts.ErrConfigUnavailable.Error()
		h.write(w, http.StatusOK, artifacts.ConfigView{
			Schema:           artifacts.ConfigSchema,
			Available:        false,
			Writable:         false,
			Persistent:       false,
			Reason:           &reason,
			BuiltInHarnesses: append([]string{}, artifactscan.BuiltInHarnesses...),
			WorkspaceRoots:   []string{},
			Config: artifacts.ArtifactsConfig{
				Roots:     []artifacts.ConfigRoot{},
				Exclude:   []string{},
				Harnesses: []string{},
				Limits: artifacts.ConfigLimits{
					MaxFiles:   artifactscan.DefaultMaxFiles,
					MaxSeconds: float64(artifactscan.DefaultMaxSeconds),
				},
			},
		})
		return
	}
	h.write(w, http.StatusOK, h.config.Artifacts.ReadConfig(r.Context()))
}

// rawHasLoneSurrogate reports whether a raw JSON string token contains an
// unpaired UTF-16 surrogate escape (\uD800-\uDFFF) that json.Unmarshal would
// silently replace with U+FFFD.
func rawHasLoneSurrogate(raw json.RawMessage) bool {
	s := string(bytes.TrimSpace(raw))
	if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
		return true
	}
	inner := s[1 : len(s)-1]
	for i := 0; i < len(inner); i++ {
		if inner[i] != '\\' {
			continue
		}
		if i+1 >= len(inner) {
			return true
		}
		if inner[i+1] != 'u' {
			i++
			continue
		}
		if i+6 > len(inner) {
			return true
		}
		v, err := strconv.ParseUint(inner[i+2:i+6], 16, 16)
		if err != nil {
			return true
		}
		i += 5
		if v >= 0xDC00 && v <= 0xDFFF {
			return true // trailing low surrogate without leading high surrogate
		}
		if v >= 0xD800 && v <= 0xDBFF {
			if i+6 >= len(inner) || inner[i+1] != '\\' || inner[i+2] != 'u' {
				return true
			}
			low, err := strconv.ParseUint(inner[i+3:i+7], 16, 16)
			if err != nil || low < 0xDC00 || low > 0xDFFF {
				return true
			}
			i += 6
		}
	}
	return false
}

func strictValidJSONString(raw json.RawMessage) (string, bool) {
	if rawHasLoneSurrogate(raw) {
		return "", false
	}
	return names.StrictString(raw)
}

func strictBoundedFloat(raw json.RawMessage, maxVal float64) (float64, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return 0, false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return 0, false
	}
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	if _, err := dec.Token(); err == nil {
		return 0, false
	}
	f, err := strconv.ParseFloat(string(n), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 || f > maxVal {
		return 0, false
	}
	return f, true
}

func decodeArtifactsConfig(raw json.RawMessage) (artifacts.ArtifactsConfig, bool) {
	fields, err := names.StrictObject(raw)
	if err != nil || !names.HasMembers(fields, "roots", "exclude", "harnesses", "limits") {
		return artifacts.ArtifactsConfig{}, false
	}

	rawRoots, ok := decodeStrictArray(fields["roots"])
	if !ok || len(rawRoots) == 0 || len(rawRoots) > 200 {
		return artifacts.ArtifactsConfig{}, false
	}
	roots := make([]artifacts.ConfigRoot, 0, len(rawRoots))
	for _, rr := range rawRoots {
		rf, err := names.StrictObject(rr)
		if err != nil || !names.HasMembers(rf, "path", "mode", "maxDepth") {
			return artifacts.ArtifactsConfig{}, false
		}
		p, pOK := strictValidJSONString(rf["path"])
		mode, mOK := strictValidJSONString(rf["mode"])
		depth, dOK := strictBoundedInt(rf["maxDepth"], 0, 100)
		if !pOK || !mOK || !dOK || p == "" || len(p) > 4096 || !utf8.ValidString(p) || strings.ContainsRune(p, 0) {
			return artifacts.ArtifactsConfig{}, false
		}
		switch mode {
		case "discover", "bundles", "shallow", "protected":
		default:
			return artifacts.ArtifactsConfig{}, false
		}
		roots = append(roots, artifacts.ConfigRoot{Path: p, Mode: mode, MaxDepth: depth})
	}

	rawExclude, ok := decodeStrictArray(fields["exclude"])
	if !ok || len(rawExclude) > artifactscan.MaxExcludeEntries {
		return artifacts.ArtifactsConfig{}, false
	}
	exclude := make([]string, 0, len(rawExclude))
	for _, re := range rawExclude {
		pat, sOK := strictValidJSONString(re)
		if !sOK || len(pat) > artifactscan.MaxExcludePatternBytes || !utf8.ValidString(pat) || strings.ContainsRune(pat, 0) {
			return artifacts.ArtifactsConfig{}, false
		}
		exclude = append(exclude, pat)
	}

	rawHarnesses, ok := decodeStrictArray(fields["harnesses"])
	if !ok || len(rawHarnesses) > len(artifactscan.BuiltInHarnesses) {
		return artifacts.ArtifactsConfig{}, false
	}
	harnesses := make([]string, 0, len(rawHarnesses))
	seenHarnesses := map[string]bool{}
	for _, rh := range rawHarnesses {
		id, sOK := strictValidJSONString(rh)
		if !sOK || id == "" || len(id) > 64 || !utf8.ValidString(id) || strings.ContainsRune(id, 0) || seenHarnesses[id] {
			return artifacts.ArtifactsConfig{}, false
		}
		seenHarnesses[id] = true
		harnesses = append(harnesses, id)
	}

	limFields, err := names.StrictObject(fields["limits"])
	if err != nil || !names.HasMembers(limFields, "maxFiles", "maxSeconds") {
		return artifacts.ArtifactsConfig{}, false
	}
	maxFiles, mfOK := strictBoundedInt(limFields["maxFiles"], 1, artifactscan.MaxEditableFiles)
	maxSeconds, msOK := strictBoundedFloat(limFields["maxSeconds"], artifactscan.MaxEditableSeconds)
	if !mfOK || !msOK {
		return artifacts.ArtifactsConfig{}, false
	}

	return artifacts.ArtifactsConfig{
		Roots:     roots,
		Exclude:   exclude,
		Harnesses: harnesses,
		Limits: artifacts.ConfigLimits{
			MaxFiles:   maxFiles,
			MaxSeconds: maxSeconds,
		},
	}, true
}

func (h *Handler) saveArtifactsConfig(w http.ResponseWriter, r *http.Request) {
	members, ok := h.readJSONPost(w, r, artifactsConfigBodyLimit)
	if !ok {
		return
	}
	if !names.HasMembers(members, "ifRevision", "config") {
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
		return
	}
	ifRevision, revOK := strictValidJSONString(members["ifRevision"])
	if !revOK || ifRevision == "" || len(ifRevision) > 128 || !utf8.ValidString(ifRevision) || strings.ContainsRune(ifRevision, 0) {
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
		return
	}
	cfg, cfgOK := decodeArtifactsConfig(members["config"])
	if !cfgOK {
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
		return
	}
	if h.config.Artifacts == nil {
		h.failure(w, http.StatusServiceUnavailable, artifacts.ErrConfigUnavailable.Error())
		return
	}
	saved, err := h.config.Artifacts.SaveConfig(r.Context(), ifRevision, cfg)
	if err != nil {
		switch {
		case errors.Is(err, artifacts.ErrConfigInvalid):
			h.failure(w, http.StatusUnprocessableEntity, artifacts.ErrConfigInvalid.Error())
		case errors.Is(err, artifacts.ErrConfigConflict):
			h.failure(w, http.StatusConflict, artifacts.ErrConfigConflict.Error())
		case errors.Is(err, artifacts.ErrScanRunning):
			h.failure(w, http.StatusConflict, artifacts.ErrScanRunning.Error())
		case errors.Is(err, artifacts.ErrConfigWriteUncertain):
			h.failure(w, http.StatusServiceUnavailable, artifacts.ErrConfigWriteUncertain.Error())
		default:
			h.failure(w, http.StatusServiceUnavailable, artifacts.ErrConfigUnavailable.Error())
		}
		return
	}
	h.write(w, http.StatusOK, saved)
}
