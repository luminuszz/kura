package syncer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/daviribeiro/kura/internal/config"
	"github.com/daviribeiro/kura/internal/s3client"
	"github.com/daviribeiro/kura/internal/state"
)

// VerifyOptions configures a consistency check between local disk, state.db, and remote storage.
type VerifyOptions struct {
	Target config.TargetConfig
	Store  s3client.ObjectStore
	State  state.Store
}

// VerifyResult summarizes discrepancies found by Verify.
type VerifyResult struct {
	SyncedOK      int
	MissingRemote []string // tracked in state.db but absent in S3/R2
	OrphanRemote  []string // present in S3/R2 under Target.Prefix but absent in state.db
	MissingLocal  []string // tracked in state.db but missing on local disk
}

// Verify compares tracked files in state.db against remote objects under Target.Prefix
// and files on local disk.
func Verify(ctx context.Context, opts VerifyOptions) (*VerifyResult, error) {
	recs, err := opts.State.ListFilesByTarget(ctx, opts.Target.Name)
	if err != nil {
		return nil, fmt.Errorf("list state files: %w", err)
	}

	listPrefix := buildRemoteKey(opts.Target.Prefix, "")
	objs, err := opts.Store.ListObjects(ctx, listPrefix)
	if err != nil {
		return nil, fmt.Errorf("list remote objects: %w", err)
	}

	remoteKeys := make(map[string]struct{}, len(objs))
	for _, obj := range objs {
		if strings.HasSuffix(obj.Key, "/") {
			continue
		}
		remoteKeys[obj.Key] = struct{}{}
	}

	res := &VerifyResult{}
	trackedKeys := make(map[string]struct{}, len(recs))

	for _, rec := range recs {
		if err := ctx.Err(); err != nil {
			return res, err
		}

		remoteKey := rec.RemoteKey
		if remoteKey == "" {
			remoteKey = buildRemoteKey(opts.Target.Prefix, rec.RelPath)
		}
		trackedKeys[remoteKey] = struct{}{}

		_, remoteExists := remoteKeys[remoteKey]
		if !remoteExists {
			res.MissingRemote = append(res.MissingRemote, remoteKey)
		}

		localPath := filepath.Join(opts.Target.LocalPath, filepath.FromSlash(rec.RelPath))
		_, statErr := os.Lstat(localPath)
		localExists := statErr == nil
		if statErr != nil {
			if errors.Is(statErr, os.ErrNotExist) {
				res.MissingLocal = append(res.MissingLocal, rec.RelPath)
			} else {
				return res, fmt.Errorf("stat local file %s: %w", rec.RelPath, statErr)
			}
		}

		if remoteExists && localExists {
			res.SyncedOK++
		}
	}

	for _, obj := range objs {
		if strings.HasSuffix(obj.Key, "/") {
			continue
		}
		if _, tracked := trackedKeys[obj.Key]; !tracked {
			res.OrphanRemote = append(res.OrphanRemote, obj.Key)
		}
	}

	sort.Strings(res.MissingRemote)
	sort.Strings(res.OrphanRemote)
	sort.Strings(res.MissingLocal)

	return res, nil
}
