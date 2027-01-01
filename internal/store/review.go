package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Verdicts are the values a model verdict or an operator call can take, best
// first.
var Verdicts = []string{"pursue", "stretch", "skip"}

// dismissedFilter is true for postings the operator dismissed and that have
// not changed since. It expects postings aliased as p and a LEFT JOIN of
// posting_reviews aliased as r.
const dismissedFilter = "((r.dismissed_content_hash = p.content_hash) IS TRUE)"

// ErrApplicationInUse is returned when an undo would discard an application
// that has gained history since the action it reverses.
var ErrApplicationInUse = errors.New("application has changed and can no longer be undone")

// SetReviewVerdict records the operator's own verdict on a posting, which
// takes precedence over the model's. An empty verdict withdraws it.
func SetReviewVerdict(ctx context.Context, pool *pgxpool.Pool, postingID int64, verdict string) error {
	_, err := pool.Exec(ctx, `
		INSERT INTO posting_reviews (posting_id, verdict) VALUES ($1, NULLIF($2, ''))
		ON CONFLICT (posting_id) DO UPDATE SET verdict = EXCLUDED.verdict, updated_at = now()
	`, postingID, verdict)
	return reviewError("recording verdict", postingID, err)
}

// SetReviewReason records why the operator decided as they did.
func SetReviewReason(ctx context.Context, pool *pgxpool.Pool, postingID int64, reason string) error {
	_, err := pool.Exec(ctx, `
		INSERT INTO posting_reviews (posting_id, reason) VALUES ($1, NULLIF($2, ''))
		ON CONFLICT (posting_id) DO UPDATE SET reason = EXCLUDED.reason, updated_at = now()
	`, postingID, reason)
	return reviewError("recording reason", postingID, err)
}

// DismissPosting hides a posting until its content changes. A saved
// application for it is kept, so restoring the posting brings that back too.
func DismissPosting(ctx context.Context, pool *pgxpool.Pool, postingID int64) error {
	tag, err := pool.Exec(ctx, `
		INSERT INTO posting_reviews (posting_id, dismissed_content_hash)
		SELECT id, content_hash FROM postings WHERE id = $1
		ON CONFLICT (posting_id) DO UPDATE SET
			dismissed_content_hash = EXCLUDED.dismissed_content_hash, updated_at = now()
	`, postingID)
	if err != nil {
		return fmt.Errorf("dismissing posting %d: %w", postingID, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrPostingNotFound
	}
	return nil
}

// RestorePosting reverses DismissPosting.
func RestorePosting(ctx context.Context, pool *pgxpool.Pool, postingID int64) error {
	_, err := pool.Exec(ctx, `
		UPDATE posting_reviews SET dismissed_content_hash = NULL, updated_at = now() WHERE posting_id = $1
	`, postingID)
	return reviewError("restoring", postingID, err)
}

// SavePosting marks a posting as one to apply to later. A posting that
// already has an application is left as it is.
func SavePosting(ctx context.Context, pool *pgxpool.Pool, postingID int64) error {
	_, err := pool.Exec(ctx, `
		INSERT INTO applications (posting_id, status) VALUES ($1, 'identified')
		ON CONFLICT (posting_id) DO NOTHING
	`, postingID)
	return reviewError("saving", postingID, err)
}

// UnsavePosting reverses SavePosting. It returns ErrApplicationInUse if the
// application is past that stage or holds notes or correspondence.
func UnsavePosting(ctx context.Context, pool *pgxpool.Pool, postingID int64) error {
	return undoApplication(ctx, pool, postingID, `
		DELETE FROM applications a
		WHERE a.posting_id = $1 AND a.status = 'identified' AND a.notes IS NULL
		  AND NOT EXISTS (SELECT 1 FROM correspondence co WHERE co.application_id = a.id)
	`)
}

// UndoApply reverses a recent ApplyToPosting, back to saved if wasSaved is
// set and to no application otherwise. It returns ErrApplicationInUse rather
// than discard an application that is over an hour old, has moved on, or
// holds history.
func UndoApply(ctx context.Context, pool *pgxpool.Pool, postingID int64, wasSaved bool) error {
	if wasSaved {
		return undoApplication(ctx, pool, postingID, `
			UPDATE applications a
			SET status = 'identified', applied_at = NULL, resume_variant = NULL,
			    used_cover_letter = false, next_follow_up_date = NULL, updated_at = now()
			WHERE a.posting_id = $1 AND a.status = 'applied' AND a.updated_at > now() - interval '1 hour'
			  AND NOT EXISTS (SELECT 1 FROM correspondence co WHERE co.application_id = a.id)
		`)
	}
	return undoApplication(ctx, pool, postingID, `
		DELETE FROM applications a
		WHERE a.posting_id = $1 AND a.status = 'applied' AND a.notes IS NULL
		  AND a.created_at > now() - interval '1 hour'
		  AND NOT EXISTS (SELECT 1 FROM correspondence co WHERE co.application_id = a.id)
	`)
}

func undoApplication(ctx context.Context, pool *pgxpool.Pool, postingID int64, sql string) error {
	tag, err := pool.Exec(ctx, sql, postingID)
	if err != nil {
		return fmt.Errorf("undoing application for posting %d: %w", postingID, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrApplicationInUse
	}
	return nil
}

// reviewError adds context to err, reporting a missing posting as
// ErrPostingNotFound. It returns nil for a nil err.
func reviewError(action string, postingID int64, err error) error {
	if err == nil {
		return nil
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23503" {
		return ErrPostingNotFound
	}
	return fmt.Errorf("%s posting %d: %w", action, postingID, err)
}
