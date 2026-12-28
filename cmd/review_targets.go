package cmd

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var reviewCommitPrefix = regexp.MustCompile("^[0-9a-fA-F]{4,64}$")

// Numeric review IDs take precedence over all-digit SHA prefixes. Preserve
// exact lookups of older records even if their stored ref is not a full SHA.
func resolveReview(store *ReviewStore, ref string) (*ReviewRecord, error) {
	if id, err := strconv.ParseInt(ref, 10, 64); err == nil {
		r, err := store.Get(id)
		if !errors.Is(err, sql.ErrNoRows) {
			return r, err
		}
	}
	r, err := store.GetBySHA(ref)
	if errors.Is(err, sql.ErrNoRows) && reviewCommitPrefix.MatchString(ref) {
		r, err = store.byPrefix(strings.ToLower(ref))
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("no review found for %q", ref)
	}
	return r, err
}

func (r *ReviewRecord) canFix() bool {
	return r.Status == ReviewStatusOpen && len(r.Findings) > 0
}

// Validate all explicit targets before launching any fixes. A failed review
// can have partial findings that should remain available for inspection.
func (s *ReviewStore) fixTargets(refs []string) ([]*ReviewRecord, error) {
	var records []*ReviewRecord
	if len(refs) == 0 {
		open, err := s.ListOpen()
		if err != nil {
			return nil, err
		}
		for _, r := range open {
			if r.canFix() {
				records = append(records, r)
			}
		}
		return records, nil
	}

	seen := make(map[int64]bool)
	for _, ref := range refs {
		r, err := resolveReview(s, ref)
		if err != nil {
			return nil, err
		}
		if !r.canFix() {
			return nil, fmt.Errorf("review #%d has no open findings (status %s)", r.ID, r.Status)
		}
		if !seen[r.ID] {
			records = append(records, r)
			seen[r.ID] = true
		}
	}
	return records, nil
}

// Only a completed review of the exact fix commit may advance refinement.
func awaitReview(ctx context.Context, store *ReviewStore, sha string, timeout time.Duration) (*ReviewRecord, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	for {
		r, err := store.GetBySHA(sha)
		if err != nil {
			return nil, err
		}
		switch {
		case r.Status == ReviewStatusPassed, r.canFix():
			return r, nil
		case r.Status == ReviewStatusPending, r.Status == ReviewStatusRunning:
			select {
			case <-ctx.Done():
				return nil, fmt.Errorf("waiting for review #%d: %w", r.ID, ctx.Err())
			case <-time.After(250 * time.Millisecond):
			}
		default:
			return nil, fmt.Errorf("review #%d did not complete successfully (status %s)", r.ID, r.Status)
		}
	}
}
