package api

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/komiljonov/ghostman/internal/db"
)

// Activity tracking feeds the admin dashboard: users.last_active_at and
// user_activity_days on every authenticated call, projects.last_active_at on
// every project access check. "Active" is any API use, reads included.
//
// Writes are throttled in memory to one per entity per activityInterval, plus
// one more whenever the analytics day changes, so a busy user costs one small
// UPDATE every few minutes rather than one per request. Like the rate
// limiters this is per instance: a second instance would only write a little
// more often.
const (
	activityInterval = 5 * time.Minute

	// activityWriteTimeout bounds one activity write. It runs detached from
	// the request's cancellation: a client hanging up is still activity.
	activityWriteTimeout = 2 * time.Second

	// activitySweepAt is the map size that triggers dropping entries older
	// than the interval, so memory stays bounded by recently active entities.
	activitySweepAt = 10000
)

// activityStore is the subset of the store the tracker writes with.
type activityStore interface {
	TouchUserActivity(ctx context.Context, arg db.TouchUserActivityParams) error
	TouchProjectActivity(ctx context.Context, id uuid.UUID) error
}

// activityTracker records user and project activity. A nil tracker records
// nothing, which handler tests rely on.
type activityTracker struct {
	store  activityStore
	logger *slog.Logger
	loc    *time.Location
	tz     string
	now    func() time.Time

	users    throttle
	projects throttle
}

func newActivityTracker(store activityStore, logger *slog.Logger, tz string) (*activityTracker, error) {
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, err
	}
	return &activityTracker{
		store:    store,
		logger:   logger,
		loc:      loc,
		tz:       tz,
		now:      time.Now,
		users:    newThrottle(),
		projects: newThrottle(),
	}, nil
}

// touchUser records that userID made an authenticated call.
func (t *activityTracker) touchUser(ctx context.Context, userID uuid.UUID) {
	if t == nil || !t.users.due(userID, t.now(), t.loc) {
		return
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), activityWriteTimeout)
	defer cancel()

	if err := t.store.TouchUserActivity(ctx, db.TouchUserActivityParams{ID: userID, Column2: t.tz}); err != nil {
		// Forget the mark so the next call retries; the request itself is
		// unaffected.
		t.users.forget(userID)
		t.logger.WarnContext(ctx, "recording user activity", errorAttr(err))
	}
}

// touchProject records that someone reached projectID.
func (t *activityTracker) touchProject(ctx context.Context, projectID uuid.UUID) {
	if t == nil || !t.projects.due(projectID, t.now(), t.loc) {
		return
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), activityWriteTimeout)
	defer cancel()

	if err := t.store.TouchProjectActivity(ctx, projectID); err != nil {
		t.projects.forget(projectID)
		t.logger.WarnContext(ctx, "recording project activity", errorAttr(err))
	}
}

// throttle remembers when each id was last written.
type throttle struct {
	mu   sync.Mutex
	last map[uuid.UUID]time.Time
}

func newThrottle() throttle {
	return throttle{last: make(map[uuid.UUID]time.Time)}
}

// due reports whether id should be written now, and if so marks it written.
// It is due when never written, when the interval has passed, or when the
// day (in loc) has changed since: every active day must reach the day table.
func (th *throttle) due(id uuid.UUID, now time.Time, loc *time.Location) bool {
	th.mu.Lock()
	defer th.mu.Unlock()

	if last, ok := th.last[id]; ok && now.Sub(last) < activityInterval && sameDay(last, now, loc) {
		return false
	}

	if len(th.last) >= activitySweepAt {
		for key, at := range th.last {
			if now.Sub(at) >= activityInterval {
				delete(th.last, key)
			}
		}
	}

	th.last[id] = now
	return true
}

func (th *throttle) forget(id uuid.UUID) {
	th.mu.Lock()
	defer th.mu.Unlock()
	delete(th.last, id)
}

func sameDay(a, b time.Time, loc *time.Location) bool {
	ay, am, ad := a.In(loc).Date()
	by, bm, bd := b.In(loc).Date()
	return ay == by && am == bm && ad == bd
}
