// Package store is the seam to the exposure and conversion records.
package store

import "context"

// Store records who saw which variant and who converted. One exposure and one conversion per user per experiment.
type Store interface {
	// RecordExposure stores the user's first variant; later calls return inserted=false and change nothing.
	RecordExposure(ctx context.Context, uid, experimentID, variant string) (inserted bool, err error)
	// RecordConversion stores a conversion for a user who has an exposure. variant is the exposure's
	// variant and is only set when inserted is true. No exposure, or already converted: inserted=false.
	RecordConversion(ctx context.Context, uid, experimentID string) (variant string, inserted bool, err error)
}
