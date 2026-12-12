package notify

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/Aohzan/kartenn/internal/i18n"
	"github.com/Aohzan/kartenn/internal/webpush"
)

// RunHour is the hour of the day, in the time zone of the instance, when
// the reminders go.
const RunHour = 9

const (
	// maxWait bounds a wait for the next run: a clock that jumps, or a
	// machine that slept, delays the run by at most that much.
	maxWait = 10 * time.Minute
	// runTimeout bounds a run: the reminders not sent by then are released
	// for the next run.
	runTimeout = time.Hour
	// sendTimeout bounds the post of a message to a push service.
	sendTimeout = 10 * time.Second
	// workers is how many users get their reminders at once; the reminders
	// of a user go one after the other.
	workers = 4
	// leaseTTL is how long a claim stays with the instance that made it:
	// one left undelivered longer, by an instance that stopped, is taken
	// again.
	leaseTTL = 15 * time.Minute
	// releaseTimeout bounds the release of a claim, made after ctx ended.
	releaseTimeout = 5 * time.Second
	// retryAfter is when the reminders that reached no device go again,
	// once, after a daily run.
	retryAfter = time.Hour
	// catchUpDays: a reminder of a threshold already passed is skipped
	// when the next threshold the user wants is that many days away or
	// less; that one goes instead.
	catchUpDays = 2
)

// Reminders sends the expiry reminders: every day at RunHour, for every
// card that is not archived, spent nor used, to every member of its wallet
// who has a device, at the thresholds they want.
type Reminders struct {
	push  *Push
	i18n  *i18n.Bundle
	tz    *time.Location
	now   func() time.Time
	after func(time.Duration) <-chan time.Time
}

// RemindersOptions configure NewReminders.
type RemindersOptions struct {
	// I18n translates the reminders, in the language of each user or else
	// of each device.
	I18n *i18n.Bundle
	// TimeZone is the time zone of RunHour and of the days, UTC when nil.
	TimeZone *time.Location
	// Now is the clock, time.Now when nil.
	Now func() time.Time
	// After waits, time.After when nil.
	After func(time.Duration) <-chan time.Time
}

// NewReminders returns the reminders sent by push.
func NewReminders(push *Push, o RemindersOptions) *Reminders {
	r := &Reminders{push: push, i18n: o.I18n, tz: o.TimeZone, now: o.Now, after: o.After}
	if r.tz == nil {
		r.tz = time.UTC
	}
	if r.now == nil {
		r.now = time.Now
	}
	if r.after == nil {
		r.after = time.After
	}
	return r
}

// runTime is RunHour on the day of t, in tz.
func runTime(t time.Time, tz *time.Location) time.Time {
	y, m, d := t.In(tz).Date()
	return time.Date(y, m, d, RunHour, 0, 0, 0, tz)
}

// nextRun is the first RunHour after t, in tz: today's or tomorrow's.
func nextRun(t time.Time, tz *time.Location) time.Time {
	next := runTime(t, tz)
	if t.Before(next) {
		return next
	}
	y, m, d := t.In(tz).Date()
	return time.Date(y, m, d+1, RunHour, 0, 0, 0, tz)
}

// today is the day of t in tz, at 00:00 UTC as the expiry dates.
func today(t time.Time, tz *time.Location) time.Time {
	y, m, d := t.In(tz).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// daysLeft counts the days from today to an expiry date, both at 00:00
// UTC: 0 on the last valid day, negative once expired.
func daysLeft(today, expiresOn time.Time) int {
	return int(expiresOn.Sub(today) / (24 * time.Hour))
}

// threshold is the threshold whose reminder is due days before the expiry:
// the nearest one at or above days that the user wants. A threshold
// already passed (a card added late, a run missed) is skipped when the
// next one the user wants is at most catchUpDays away: a card added 8 days
// before its expiry gets J-7 the next day, not J-30 then J-7.
func (p Prefs) threshold(days int) (int, bool) {
	if days < 0 {
		return 0, false
	}
	best, lower := 0, 0
	for _, t := range Thresholds {
		switch {
		case !p[t]:
		case t >= days && (best == 0 || t < best):
			best = t
		case t < days && t > lower:
			lower = t
		}
	}
	if best == 0 || days < best && lower != 0 && days-lower <= catchUpDays {
		return 0, false
	}
	return best, true
}

// Run sends the reminders every day at RunHour until ctx is done, and at
// once when today's RunHour has passed without a completed run, which a
// stopped server missed. The reminders that reached no device go again
// retryAfter later, once. The notifications table keeps a reminder from
// going twice.
func (r *Reminders) Run(ctx context.Context) {
	now := r.now()
	due := nextRun(now, r.tz)
	if !now.Before(runTime(now, r.tz)) {
		done, err := r.push.store.ranOn(ctx, today(now, r.tz))
		if err != nil {
			slog.ErrorContext(ctx, "expiry reminders", "error", err)
		}
		if !done {
			due = now
		}
	}
	var retry time.Time
	for {
		next := due
		if !retry.IsZero() && retry.Before(due) {
			next = retry
		}
		if !r.wait(ctx, next) {
			return
		}
		start := r.now()
		if next.Equal(retry) && start.Before(due) {
			retry = time.Time{}
			r.sendLogged(ctx, start, false)
			continue
		}
		// From the start of the run: a run ending after the next RunHour
		// does not skip that day.
		due = nextRun(start, r.tz)
		retry = time.Time{}
		if report := r.sendLogged(ctx, start, true); report.Failed > 0 {
			retry = start.Add(retryAfter)
		}
	}
}

// wait waits until t; false when ctx ended first.
func (r *Reminders) wait(ctx context.Context, t time.Time) bool {
	for wait := t.Sub(r.now()); wait > 0; wait = t.Sub(r.now()) {
		select {
		case <-ctx.Done():
			return false
		case <-r.after(min(wait, maxWait)):
		}
	}
	return ctx.Err() == nil
}

// sendLogged sends the reminders and logs the report. A daily run that
// completes is recorded for its day.
func (r *Reminders) sendLogged(ctx context.Context, start time.Time, daily bool) Report {
	report, err := r.Send(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "expiry reminders", "due", report.Due, "sent", report.Sent, "failed", report.Failed, "error", err)
		return report
	}
	slog.InfoContext(ctx, "expiry reminders", "due", report.Due, "sent", report.Sent, "failed", report.Failed, "retry", !daily)
	if daily {
		if err := r.push.store.finishRun(ctx, today(start, r.tz), r.now()); err != nil {
			slog.ErrorContext(ctx, "expiry reminders", "error", err)
		}
	}
	return report
}

// Report tells what Send did.
type Report struct {
	// Due counts the reminders due and not sent before.
	Due int
	// Sent counts those that reached at least one device.
	Sent int
	// Failed counts those that reached none, or could not be claimed:
	// they go again at the next run, while they are due.
	Failed int
}

// Send sends the reminders due now that were not sent yet, to workers
// users at a time, within runTimeout. A reminder is claimed first in the
// notifications table, so that two instances never both send it, and
// released when it reached no device, or when ctx ends first. A device
// that fails is skipped for the rest of the run. The error is that of ctx
// when it ended, or of the list of the cards.
func (r *Reminders) Send(ctx context.Context) (Report, error) {
	ctx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()
	now := r.now()
	day := today(now, r.tz)
	cards, err := r.push.store.dueCards(ctx, day.AddDate(0, 0, -1), now)
	if err != nil {
		return Report{}, err
	}
	b := &batch{r: r, now: now, day: day}
	jobs := make(chan []dueCard)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for user := range jobs {
				b.remindUser(ctx, user)
			}
		})
	}
feed:
	// The cards come ordered by user.
	for len(cards) > 0 {
		n := 1
		for n < len(cards) && cards[n].UserID == cards[0].UserID {
			n++
		}
		select {
		case jobs <- cards[:n]:
		case <-ctx.Done():
			break feed
		}
		cards = cards[n:]
	}
	close(jobs)
	wg.Wait()
	return b.report, ctx.Err()
}

// batch is a run of Send.
type batch struct {
	r      *Reminders
	now    time.Time
	day    time.Time
	mu     sync.Mutex
	report Report
}

func (b *batch) count(field *int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	*field++
}

// devices are the devices of a user in a run, read at their first due
// reminder; a device that fails is skipped for the rest of the run.
type devices struct {
	list    []Device
	read    bool
	failing map[int64]bool
}

// remindUser sends the due reminders of the cards of a user.
func (b *batch) remindUser(ctx context.Context, cards []dueCard) {
	ds := &devices{failing: map[int64]bool{}}
	for _, c := range cards {
		if ctx.Err() != nil {
			return
		}
		b.remind(ctx, c, ds)
	}
}

// remind sends the reminder of a card to the devices of its user, when one
// is due and not sent yet. Errors are logged with the card: the run goes
// on with the next one.
func (b *batch) remind(ctx context.Context, c dueCard, ds *devices) {
	store := b.r.push.store
	days := daysLeft(b.day, c.ExpiresOn)
	threshold, ok := c.Prefs.threshold(days)
	if !ok || ctx.Err() != nil {
		return
	}
	claim, err := store.claim(ctx, c, threshold, b.now)
	if err != nil {
		slog.ErrorContext(ctx, "expiry reminder", "user", c.UserID, "card", c.CardID, "error", err)
		b.count(&b.report.Failed)
		return
	}
	if claim == 0 {
		return // sent before, being sent by another instance, or a lower one was
	}
	b.count(&b.report.Due)
	delivered := false
	defer func() {
		if delivered {
			return
		}
		b.count(&b.report.Failed)
		// Released even when ctx ended: the next run sends it.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
		defer cancel()
		if err := store.release(rctx, claim); err != nil {
			slog.ErrorContext(ctx, "expiry reminder", "user", c.UserID, "card", c.CardID, "error", err)
		}
	}()
	if !ds.read {
		list, err := store.Devices(ctx, c.UserID)
		if err != nil {
			slog.ErrorContext(ctx, "expiry reminder", "user", c.UserID, "card", c.CardID, "error", err)
			return
		}
		ds.list, ds.read = list, true
	}
	sent := 0
	for _, d := range ds.list {
		if ds.failing[d.ID] || ctx.Err() != nil {
			continue
		}
		sctx, cancel := context.WithTimeout(ctx, sendTimeout)
		err := b.r.push.Send(sctx, d, b.r.notification(c, days, d))
		cancel()
		if err != nil {
			ds.failing[d.ID] = true
			if !errors.Is(err, webpush.ErrGone) {
				slog.WarnContext(ctx, "expiry reminder not delivered", "user", c.UserID, "card", c.CardID, "device", d.ID, "error", err)
			}
			continue
		}
		sent++
	}
	if sent == 0 {
		return
	}
	delivered = true
	b.count(&b.report.Sent)
	if err := store.delivered(context.WithoutCancel(ctx), claim, b.r.now()); err != nil {
		slog.ErrorContext(ctx, "expiry reminder", "user", c.UserID, "card", c.CardID, "error", err)
	}
	slog.InfoContext(ctx, "expiry reminder sent", "user", c.UserID, "card", c.CardID, "threshold", threshold, "days", days, "devices", sent)
}

// notification is the reminder of a card for a device: brand, days left and
// the path of the card's page, which the service worker resolves, in the
// language of the user, else of the device.
func (r *Reminders) notification(c dueCard, days int, d Device) Notification {
	l := r.i18n.Match(c.Locale, d.Lang)
	var body string
	switch days {
	case 0:
		body = l.T("push.expiry.today")
	case 1:
		body = l.T("push.expiry.tomorrow")
	default:
		body = l.N("push.expiry.days", days)
	}
	if c.Label != "" {
		body = c.Label + " · " + body
	}
	id := strconv.FormatInt(c.CardID, 10)
	return Notification{Title: c.Brand, Body: body, URL: "/cards/" + id, Tag: "card-" + id, Lang: l.Lang()}
}

// dueCard is a card with an expiry date, for one member of its wallet.
type dueCard struct {
	UserID int64
	// Locale is the user's language setting, empty to follow the device.
	Locale    string
	CardID    int64
	Brand     string
	Label     string
	ExpiresOn time.Time
	Prefs     Prefs
}

// dueCards returns, for every user who has a device of a lasting session,
// the cards of their wallets that expire from since on, and are not
// archived, spent nor used.
func (s *Store) dueCards(ctx context.Context, since, now time.Time) ([]dueCard, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT m.user_id, coalesce(u.locale, ''), c.id, b.name, c.label, c.expires_on,
    coalesce(p.expiry_30, TRUE), coalesce(p.expiry_7, TRUE), coalesce(p.expiry_1, TRUE)
FROM cards c
JOIN wallet_members m ON m.wallet_id = c.wallet_id
JOIN users u ON u.id = m.user_id
JOIN brands b ON b.id = c.brand_id
LEFT JOIN notify_prefs p ON p.user_id = m.user_id
WHERE c.expires_on >= $1 AND c.archived_at IS NULL AND u.disabled_at IS NULL
    AND (c.kind <> 'voucher' OR c.used_at IS NULL)
    AND (c.kind <> 'gift' OR c.face_value > (SELECT coalesce(sum(t.amount), 0) FROM transactions t WHERE t.card_id = c.id))
    AND EXISTS (SELECT 1 FROM push_subs d JOIN sessions s ON s.id_hash = d.session_hash
        WHERE d.user_id = m.user_id AND s.expires_at > $2)
ORDER BY m.user_id, c.expires_on, c.id`, since, now.UTC())
	if err != nil {
		return nil, fmt.Errorf("list the cards to remind of: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var cards []dueCard
	for rows.Next() {
		var (
			c           dueCard
			d30, d7, d1 bool
		)
		if err := rows.Scan(&c.UserID, &c.Locale, &c.CardID, &c.Brand, &c.Label, &c.ExpiresOn, &d30, &d7, &d1); err != nil {
			return nil, fmt.Errorf("list the cards to remind of: %w", err)
		}
		c.ExpiresOn = c.ExpiresOn.UTC()
		c.Prefs = Prefs{30: d30, 7: d7, 1: d1}
		cards = append(cards, c)
	}
	return cards, rows.Err()
}

// claim records the reminder of a card at a threshold for its user, a
// lease of the instance until it is delivered, and returns its id. It
// takes again a lease older than leaseTTL. 0 when it was delivered or
// claimed before, or when a reminder of a lower threshold of the same
// expiry exists: one reminder per card at a time, even after a change of
// the settings.
func (s *Store) claim(ctx context.Context, c dueCard, threshold int, now time.Time) (int64, error) {
	now = now.UTC()
	var id int64
	err := s.db.QueryRowContext(ctx, `INSERT INTO notifications (user_id, card_id, kind, threshold, expires_on, claimed_at)
SELECT $1, $2, 'expiry', $3, $4, $5
WHERE NOT EXISTS (SELECT 1 FROM notifications n
    WHERE n.card_id = $2 AND n.user_id = $1 AND n.kind = 'expiry' AND n.expires_on = $4 AND n.threshold < $3)
ON CONFLICT DO NOTHING RETURNING id`,
		c.UserID, c.CardID, threshold, c.ExpiresOn, now).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		err = s.db.QueryRowContext(ctx, `UPDATE notifications SET claimed_at = $5
WHERE card_id = $2 AND user_id = $1 AND kind = 'expiry' AND threshold = $3 AND expires_on = $4
    AND delivered_at IS NULL AND claimed_at < $6
RETURNING id`, c.UserID, c.CardID, threshold, c.ExpiresOn, now, now.Add(-leaseTTL)).Scan(&id)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("claim the reminder of card %d: %w", c.CardID, err)
	}
	return id, nil
}

// delivered records that a claimed reminder reached a device.
func (s *Store) delivered(ctx context.Context, id int64, now time.Time) error {
	if _, err := s.db.ExecContext(ctx, "UPDATE notifications SET delivered_at = $1 WHERE id = $2", now.UTC(), id); err != nil {
		return fmt.Errorf("record reminder %d: %w", id, err)
	}
	return nil
}

// release deletes a claimed reminder that reached no device: the next run
// sends it again.
func (s *Store) release(ctx context.Context, id int64) error {
	if _, err := s.db.ExecContext(ctx, "DELETE FROM notifications WHERE id = $1 AND delivered_at IS NULL", id); err != nil {
		return fmt.Errorf("release reminder %d: %w", id, err)
	}
	return nil
}

// ranOn tells whether the run of a day completed.
func (s *Store) ranOn(ctx context.Context, day time.Time) (bool, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM notify_runs WHERE day = $1", day).Scan(&n); err != nil {
		return false, fmt.Errorf("read the runs of the reminders: %w", err)
	}
	return n > 0, nil
}

// finishRun records that the run of a day completed.
func (s *Store) finishRun(ctx context.Context, day, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO notify_runs (day, finished_at) VALUES ($1, $2)
ON CONFLICT (day) DO UPDATE SET finished_at = excluded.finished_at`, day, now.UTC())
	if err != nil {
		return fmt.Errorf("record the run of the reminders: %w", err)
	}
	return nil
}
