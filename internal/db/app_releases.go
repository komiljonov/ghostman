package db

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

var (
	// ErrReleaseYanked means assets were published to a yanked version.
	ErrReleaseYanked = errors.New("release is yanked")

	// ErrReleaseNotesDiffer means a re-publish sent notes other than the
	// stored ones; re-publishing only adds assets.
	ErrReleaseNotesDiffer = errors.New("release notes differ")
)

// ReleaseAssetExistsError means the version already has an asset for the
// os/arch: assets are never replaced.
type ReleaseAssetExistsError struct {
	OS, Arch string
}

func (e ReleaseAssetExistsError) Error() string {
	return fmt.Sprintf("release already has a %s/%s asset", e.OS, e.Arch)
}

// PublishAppReleaseParams is one publish call. Assets need no ReleaseID.
type PublishAppReleaseParams struct {
	Version string
	Notes   string
	Assets  []AppReleaseAsset
}

// PublishAppRelease creates the version (or locks the existing one), checks
// that every asset is new, inserts the asset rows and then runs place, which
// moves the files into position, all in one transaction: if place fails
// nothing is committed. created reports a new version.
//
// When the commit itself fails after place succeeded, the caller still owns
// the placed files and must remove them.
func (s *Store) PublishAppRelease(ctx context.Context, arg PublishAppReleaseParams, place func() error) (release AppRelease, created bool, err error) {
	err = s.inTx(ctx, func(qtx *Queries) error {
		release, err = qtx.InsertAppReleaseIfAbsent(ctx, InsertAppReleaseIfAbsentParams{
			Version: arg.Version,
			Notes:   arg.Notes,
		})
		switch {
		case err == nil:
			created = true

		case errors.Is(err, pgx.ErrNoRows):
			// Existing version: lock it, so a concurrent publish of the same
			// version waits and then sees these assets.
			release, err = qtx.GetAppReleaseForUpdate(ctx, arg.Version)
			if err != nil {
				return fmt.Errorf("lock release: %w", err)
			}
			if release.Yanked {
				return ErrReleaseYanked
			}
			if arg.Notes != "" && arg.Notes != release.Notes {
				return ErrReleaseNotesDiffer
			}

			existing, listErr := qtx.ListAppReleaseAssetsByRelease(ctx, release.ID)
			if listErr != nil {
				return fmt.Errorf("list release assets: %w", listErr)
			}
			for _, have := range existing {
				for _, asset := range arg.Assets {
					if have.Os == asset.Os && have.Arch == asset.Arch {
						return ReleaseAssetExistsError{OS: asset.Os, Arch: asset.Arch}
					}
				}
			}

		default:
			return fmt.Errorf("insert release: %w", err)
		}

		for _, asset := range arg.Assets {
			if insertErr := qtx.InsertAppReleaseAsset(ctx, InsertAppReleaseAssetParams{
				ReleaseID: release.ID,
				Os:        asset.Os,
				Arch:      asset.Arch,
				Filename:  asset.Filename,
				Size:      asset.Size,
				Sha256:    asset.Sha256,
				Signature: asset.Signature,
			}); insertErr != nil {
				return fmt.Errorf("insert release asset: %w", insertErr)
			}
		}

		return place()
	})
	if err != nil {
		return AppRelease{}, false, err
	}

	return release, created, nil
}
