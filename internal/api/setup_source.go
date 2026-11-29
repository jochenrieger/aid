package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"

	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/setupstore"
)

const (
	SetupSourcePreviewBodyLimit = 65536
	SetupSourceApplyBodyLimit   = 16 << 10
	// Two targets, each with at most 64 KiB old and new bytes, including JSON
	// escaping of every source byte and bounded diff headers/metadata.
	SetupSourcePreviewLimit = 2 << 20
	SetupSourceApplyLimit   = 16 << 10
	// Longest closed planner values, two targets, separator and final newline.
	// This bound is checked before any operation can publish source bytes.
	sourceApplyMaxBytes = len(`{"results":[`) + 2*len(`{"target":"PROJECT.yml","outcome":"applied","reason":"durability-uncertain","visible":false}`) + len(`,],"refreshed":false}`) + 1
	_                   = uint(SetupSourceApplyLimit - sourceApplyMaxBytes)
)

type sourceCall struct{ cancel context.CancelFunc }

func (s *Setup) beginSource(ctx context.Context) (context.Context, func(), bool) {
	s.sourceMu.Lock()
	defer s.sourceMu.Unlock()
	if s.sourceClosed {
		return nil, nil, false
	}
	ctx, cancel := context.WithCancel(ctx)
	call := &sourceCall{cancel: cancel}
	if s.sourceCalls == nil {
		s.sourceCalls = make(map[*sourceCall]struct{})
	}
	s.sourceCalls[call] = struct{}{}
	s.sourceWG.Add(1)
	return ctx, func() {
		cancel()
		s.sourceMu.Lock()
		delete(s.sourceCalls, call)
		s.sourceMu.Unlock()
		s.sourceWG.Done()
	}, true
}

func (s *Setup) closeSource() {
	s.sourceMu.Lock()
	s.sourceClosed = true
	for call := range s.sourceCalls {
		call.cancel()
	}
	s.sourceMu.Unlock()
	s.sourceWG.Wait()
}

func sourceProject(raw json.RawMessage) (*setupstore.ProjectFields, bool) {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, true
	}
	m, err := names.StrictObject(raw)
	if err != nil || !names.HasMembers(m, "schema", "name", "kind", "org", "hosting", "phase", "cadence", "importance", "entry") {
		return nil, false
	}
	p := &setupstore.ProjectFields{}
	for key, target := range map[string]*string{"schema": &p.Schema, "name": &p.Name, "kind": &p.Kind, "org": &p.Org, "hosting": &p.Hosting, "phase": &p.Phase, "cadence": &p.Cadence, "importance": &p.Importance, "entry": &p.Entry} {
		value, ok := names.StrictString(m[key])
		if !ok {
			return nil, false
		}
		*target = value
	}
	return p, true
}

func sourceFleet(raw json.RawMessage) (*setupstore.FleetFields, bool) {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, true
	}
	m, err := names.StrictObject(raw)
	if err != nil || !names.HasMembers(m, "classification", "development_state", "note", "work_context") {
		return nil, false
	}
	p := &setupstore.FleetFields{}
	for key, target := range map[string]*string{"classification": &p.Classification, "development_state": &p.DevelopmentState, "note": &p.Note} {
		value, ok := names.StrictString(m[key])
		if !ok {
			return nil, false
		}
		*target = value
	}
	value, ok := nullableRequestString(m["work_context"])
	if !ok {
		return nil, false
	}
	p.WorkContext = value
	return p, true
}

func sourceRequest(m map[string]json.RawMessage) (setupstore.SourceRequest, bool) {
	root, rootOK := requestID(m["rootId"], setupstore.PrefixRoot)
	candidate, candidateOK := requestID(m["candidateId"], setupstore.PrefixCandidate)
	project, projectOK := sourceProject(m["project"])
	fleet, fleetOK := sourceFleet(m["fleet"])
	return setupstore.SourceRequest{RootID: root, CandidateID: candidate, Project: project, Fleet: fleet}, names.HasMembers(m, "rootId", "candidateId", "project", "fleet") && rootOK && candidateOK && projectOK && fleetOK
}

func (h *Handler) editSetupSource(w http.ResponseWriter, r *http.Request, s *Setup, m map[string]json.RawMessage) {
	// Shape validation precedes admission, authority checks and native reads.
	var request setupstore.SourceRequest
	var id string
	var ok bool
	if r.URL.Path == setupSourcePreviewPath {
		request, ok = sourceRequest(m)
	} else {
		id, ok = requestID(m["previewId"], setupstore.PrefixPreview)
		ok = ok && names.HasMembers(m, "previewId")
	}
	if !ok {
		h.failure(w, http.StatusBadRequest, "bad-request")
		return
	}
	ctx, done, admitted := s.beginSource(r.Context())
	if !admitted {
		h.setupFailure(w, setupstore.ErrUnavailable)
		return
	}
	defer done()
	if r.URL.Path == setupSourcePreviewPath {
		answer, err := s.Store.PreviewSource(ctx, request)
		if err != nil {
			h.setupFailure(w, err)
			return
		}
		// Check the complete encoded answer before exposing the confirmation ID.
		data, err := json.Marshal(answer)
		if err != nil || len(data)+1 > SetupSourcePreviewLimit {
			h.failure(w, http.StatusServiceUnavailable, "response-limit")
			return
		}
		writeSourceJSON(w, data)
		return
	}
	answer, err := s.Store.ApplySource(ctx, id)
	if err != nil {
		h.setupFailure(w, err)
		return
	}
	// This closed result has at most two fixed targets and closed reasons. Build
	// JSON from strings/bools directly: no fallible post-publication marshaller or
	// generic Handler response cap can conceal a consumed, partially applied run.
	data := sourceApplyJSON(answer)
	writeSourceJSON(w, data)
}

func writeSourceJSON(w http.ResponseWriter, data []byte) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(append(data, '\n'))
}

func sourceApplyJSON(answer setupstore.SourceApply) []byte {
	// json.Marshal of a string cannot fail. The planner's closed result set
	// fits the compile-time sourceApplyMaxBytes bound, including its newline.
	// Tests cover every reason and the real partial/uncertain result paths.
	quote := func(s string) []byte { data, _ := json.Marshal(s); return data }
	data := []byte(`{"results":[`)
	for i, result := range answer.Results {
		if i != 0 {
			data = append(data, ',')
		}
		data = append(data, `{"target":`...)
		data = append(data, quote(result.Target)...)
		data = append(data, `,"outcome":`...)
		data = append(data, quote(result.Outcome)...)
		data = append(data, `,"reason":`...)
		if result.Reason == nil {
			data = append(data, "null"...)
		} else {
			data = append(data, quote(*result.Reason)...)
		}
		data = append(data, `,"visible":`...)
		if result.Visible {
			data = append(data, "true"...)
		} else {
			data = append(data, "false"...)
		}
		data = append(data, '}')
	}
	return append(data, `],"refreshed":false}`...)
}
