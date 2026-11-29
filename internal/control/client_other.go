//go:build !unix

package control

import (
	"context"
	"time"
)

// unsupported is the provider of a system without the private socket.
type unsupported struct{}

func newSystemClient(string) Provider { return unsupported{} }

func (unsupported) View(context.Context) Envelope {
	return unavailable(ReasonPeerUnsupported, time.Now().UTC().Format(time.RFC3339))
}

func (u unsupported) Act(ctx context.Context, action Action) (Envelope, error) {
	if err := ValidateAction(action); err != nil {
		return u.View(ctx), err
	}
	return u.View(ctx), refusal(CodeUnavailable, ReasonPeerUnsupported)
}

func (u unsupported) ViewBound(ctx context.Context, expected string) (Envelope, string) {
	return u.View(ctx), ""
}
func (u unsupported) ActBound(ctx context.Context, expected string, a Action) (Envelope, string, error) {
	e, err := u.Act(ctx, a)
	return e, "", err
}
