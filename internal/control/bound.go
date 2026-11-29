//go:build unix

package control

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jochenrieger/aid/internal/work"
)

func (s *Supervisor) stamp() string { return s.config.Now().UTC().Format(time.RFC3339) }
func (s *Supervisor) sourceContext() (string, bool) {
	if s.config.Source == nil {
		return work.NoneContext(), true
	}
	source, ok := s.config.Source.(interface{ SourceContext() (string, bool) })
	if !ok {
		return "", false
	}
	value, proved := source.SourceContext()
	return value, proved && work.ValidContext(value)
}
func (s *Supervisor) matchesContext(expected string) bool {
	value, proved := s.sourceContext()
	return proved && work.ValidContext(expected) && expected == value
}
func (s *Supervisor) boundFailure() (Envelope, string, error) {
	return unavailable(ReasonSupervisorError, s.stamp()), "", refusal(CodeUnavailable, ReasonSourceUnavailable)
}
func (s *Supervisor) ViewBound(_ context.Context, expected string) (Envelope, string) {
	envelope, proof, _ := s.viewBound(expected, false)
	return envelope, proof
}

func (s *Supervisor) viewBound(expected string, wire bool) (Envelope, string, json.RawMessage) {
	// Keep the paced check, optional refresh and state snapshot in the
	// same source pass. Never hold the state mutex during a source read.
	s.sourceMu.Lock()
	if !s.matchesContext(expected) || (s.refreshSourceLocked(s.lifetime, false, expected) && !s.matchesContext(expected)) {
		s.sourceMu.Unlock()
		e, p, _ := s.boundFailure()
		return e, p, nil
	}
	s.mu.Lock()
	s.sourceMu.Unlock()
	defer s.mu.Unlock()
	if s.closing {
		e, p, _ := s.boundFailure()
		return e, p, nil
	}
	if wire {
		e, rows := s.wireEnvelopeLocked(expected == work.NoneContext())
		return e, expected, rows
	}
	envelope := s.viewLocked()
	if expected == work.NoneContext() {
		envelope.Enrollments = []Entry{}
	}
	return envelope, expected, nil
}

func (s *Supervisor) ActBound(ctx context.Context, expected string, action Action) (Envelope, string, error) {
	if !s.matchesContext(expected) || expected == work.NoneContext() {
		return s.boundFailure()
	}
	envelope, err := s.actForContext(ctx, action, false, expected)
	if !s.matchesContext(expected) {
		return s.boundFailure()
	}
	return envelope, expected, err
}
func (s *Supervisor) ReconcileBound(ctx context.Context, expected, id string) (Envelope, string, error) {
	if !s.matchesContext(expected) {
		return s.boundFailure()
	}
	err := s.reconcileForContext(id, expected)
	if !s.matchesContext(expected) {
		return s.boundFailure()
	}
	return s.View(ctx), expected, err
}

func (c *Client) ViewBound(ctx context.Context, expected string) (Envelope, string) {
	envelope, proof, _ := c.boundExchange(ctx, request{Op: opViewBound, Context: expected}, exchangeTimeout)
	return envelope, proof
}
func (c *Client) ActBound(ctx context.Context, expected string, action Action) (Envelope, string, error) {
	if err := ValidateAction(action); err != nil {
		return unavailable(ReasonSupervisorError, c.stamp()), "", err
	}
	return c.boundExchange(ctx, request{Op: opActBound, Context: expected, Action: &action}, ActionExchangeTimeout)
}
func (c *Client) ReconcileBound(ctx context.Context, expected, id string) (Envelope, string, error) {
	if !enrollmentID.MatchString(id) {
		return unavailable(ReasonSupervisorError, c.stamp()), "", refusal(CodeInvalid, ReasonInvalidRequest)
	}
	return c.boundExchange(ctx, request{Op: opReconcileBound, Context: expected, ID: id}, 30*time.Second)
}
func (c *Client) boundExchange(ctx context.Context, r request, limit time.Duration) (Envelope, string, error) {
	if !work.ValidContext(r.Context) {
		return unavailable(ReasonSupervisorError, c.stamp()), "", refusal(CodeUnavailable, ReasonSourceUnavailable)
	}
	answer, reason := c.exchange(ctx, r, limit)
	if reason != "" {
		displayReason := reason
		if reason == ReasonSourceUnavailable {
			displayReason = ReasonSupervisorError
		}
		return unavailable(displayReason, c.stamp()), "", refusal(CodeUnavailable, reason)
	}
	if answer.Context != r.Context {
		return unavailable(ReasonSupervisorError, c.stamp()), "", refusal(CodeUnavailable, ReasonSourceUnavailable)
	}
	if answer.Error != nil {
		return *answer.Envelope, answer.Context, answer.Error
	}
	return *answer.Envelope, answer.Context, nil
}

func validWireEnvelope(e Envelope) bool {
	if e.Schema != Schema || e.Enrollments == nil || len(e.Enrollments) > MaxEnrollments {
		return false
	}
	if _, err := time.Parse(time.RFC3339, e.ObservedAt); err != nil {
		return false
	}
	switch e.Availability {
	case AvailabilityOK:
		if e.Reason != "" || e.Epoch == "" || !opaqueID.MatchString(e.Epoch) {
			return false
		}
	case AvailabilityUnavailable:
		if e.Epoch != "" || len(e.Enrollments) != 0 {
			return false
		}
		switch e.Reason {
		case ReasonSupervisorAbsent, ReasonSupervisorUnverified, ReasonPeerUnsupported, ReasonProtocolUnsupported, ReasonSupervisorError, ReasonSupervisorBusy:
		default:
			return false
		}
	default:
		return false
	}
	for i, entry := range e.Enrollments {
		if !enrollmentID.MatchString(entry.ID) || (i > 0 && e.Enrollments[i-1].ID >= entry.ID) || entry.RecordKey == "" || !plainText(entry.RecordKey, 256) || entry.SurfaceID == "" || !plainText(entry.SurfaceID, 256) || !plainText(entry.Label, 80) || entry.Revision > 1<<53-1 || !opaqueID.MatchString(entry.RunID) || len(entry.Phases) > MaxPhases || len(entry.Notes) > MaxNotes || entry.Phases == nil || entry.Notes == nil {
			return false
		}
		if _, err := time.Parse(time.RFC3339, entry.ChangedAt); err != nil {
			return false
		}
		for _, note := range entry.Notes {
			if note == "" || !plainText(note, 80) {
				return false
			}
		}
	}
	return true
}
