package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/Aohzan/kartenn/internal/webpush"
)

// ttl is how long a push service keeps a notification for a device that
// is offline: a reminder of the morning is still worth it in the evening.
const ttl = 12 * time.Hour

// urgency is the Urgency of the notifications (RFC 8030): a reminder can
// wait for the device to be on a power source or the network.
const urgency = webpush.Normal

// Notification is what the service worker shows (sw.js): never a code of
// a card.
type Notification struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	// URL is the page opened by a click, on the instance.
	URL string `json:"url"`
	// Tag replaces a notification of the same tag still shown, and a
	// message of the same topic still waiting at the push service.
	Tag  string `json:"tag,omitempty"`
	Lang string `json:"lang,omitempty"`
}

// Push sends notifications to the devices.
type Push struct {
	store  *Store
	client *webpush.Client
}

// PushOptions configure NewPush.
type PushOptions struct {
	// BaseURL is the instance's URL: an https one is the VAPID subject,
	// where the push services can contact the operator.
	BaseURL *url.URL
	// HTTP posts the messages, webpush.PublicClient when nil.
	HTTP *http.Client
	// Now is the clock, time.Now when nil.
	Now func() time.Time
}

// NewPush returns a sender with the VAPID key of the store, created at the
// first start.
func NewPush(ctx context.Context, store *Store, o PushOptions) (*Push, error) {
	key, err := store.VAPID(ctx)
	if err != nil {
		return nil, err
	}
	var subject string
	if o.BaseURL != nil && o.BaseURL.Scheme == "https" {
		subject = o.BaseURL.String()
	}
	return &Push{store: store, client: &webpush.Client{Key: key, Subject: subject, HTTP: o.HTTP, Now: o.Now}}, nil
}

// Store is the store of the devices.
func (p *Push) Store() *Store { return p.store }

// PublicKey is the VAPID public key, the applicationServerKey of the
// browsers, in base64url.
func (p *Push) PublicKey() string { return p.client.Key.PublicKey() }

// Send sends a notification to a device, and records the outcome. A
// device that the push service no longer knows is deleted, and the error
// is webpush.ErrGone; so is the error of a device failing for FailingFor,
// deleted too.
func (p *Push) Send(ctx context.Context, d Device, n Notification) error {
	payload, err := json.Marshal(n)
	if err != nil {
		return err
	}
	err = p.client.Send(ctx, d.Sub, webpush.Message{Payload: payload, TTL: ttl, Urgency: urgency, Topic: topic(n.Tag)})
	// The outcome is recorded even when ctx ends.
	rec := context.WithoutCancel(ctx)
	switch {
	case err == nil:
		if derr := p.store.Delivered(rec, d); derr != nil {
			slog.ErrorContext(ctx, "push device", "error", derr)
		}
		return nil
	case errors.Is(err, webpush.ErrGone):
		if ferr := p.store.Forget(rec, d); ferr != nil {
			return errors.Join(err, ferr)
		}
		slog.InfoContext(ctx, "push device gone, deleted", "device", d.ID, "user", d.UserID)
	case ctx.Err() == nil:
		deleted, ferr := p.store.Failed(rec, d)
		if ferr != nil {
			return errors.Join(fmt.Errorf("device %d: %w", d.ID, err), ferr)
		}
		if deleted {
			slog.InfoContext(ctx, "push device failing for too long, deleted", "device", d.ID, "user", d.UserID)
			err = fmt.Errorf("%w: %w", webpush.ErrGone, err)
		}
	}
	return fmt.Errorf("device %d: %w", d.ID, err)
}

// topic is the Topic header of a tag: at most 32 characters of the
// base64url alphabet (RFC 8030), none for another tag.
func topic(tag string) string {
	if len(tag) > 32 || !onlyOf(tag, "-_") {
		return ""
	}
	return tag
}
