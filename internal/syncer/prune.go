package syncer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/daviribeiro/kura/internal/config"
	"github.com/daviribeiro/kura/internal/filter"
	"github.com/daviribeiro/kura/internal/s3client"
	"github.com/daviribeiro/kura/internal/state"
)

// PruneItem describes a remote object identified as an orphan.
type PruneItem struct {
	Key     string
	RelPath string
	Size    int64
}

// PruneOptions configures remote orphan pruning for a target.
type PruneOptions struct {
	Target  config.TargetConfig
	Store   s3client.ObjectStore
	State   state.Store
	Matcher *filter.Matcher
	DryRun  bool
}

// PruneResult summarizes the outcome of a Prune operation.
type PruneResult struct {
	Orphans       []PruneItem
	Deleted       int
	TotalBytes    int64
	Errors        int
	ErrorMessages []string
}

// Prune finds remote objects under Target.Prefix whose corresponding local file is missing
// or excluded by Matcher, and deletes them from remote storage and state.db unless DryRun is set.
func Prune(ctx context.Context, opts PruneOptions) (*PruneResult, error) {
	listPrefix := buildRemoteKey(opts.Target.Prefix, "")
	objs, err := opts.Store.ListObjects(ctx, listPrefix)
	if err != nil {
		return nil, fmt.Errorf("list remote objects: %w", err)
	}

	basePrefix := strings.Trim(opts.Target.Prefix, "/")
	res := &PruneResult{}

	for _, obj := range objs {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if strings.HasSuffix(obj.Key, "/") {
			continue
		}

		rel := obj.Key
		if basePrefix != "" {
			if !strings.HasPrefix(rel, basePrefix+"/") {
				continue
			}
			rel = strings.TrimPrefix(rel, basePrefix+"/")
		}
		if rel == "" || isUnsafeRelPath(rel) {
			continue
		}

		localPath := filepath.Join(opts.Target.LocalPath, filepath.FromSlash(rel))
		_, statErr := os.Lstat(localPath)

		isOrphan := false
		if statErr != nil {
			if errors.Is(statErr, os.ErrNotExist) {
				isOrphan = true
			} else {
				res.Errors++
				res.ErrorMessages = append(res.ErrorMessages, fmt.Sprintf("%s: %v", rel, statErr))
				continue
			}
		} else if opts.Matcher != nil && !opts.Matcher.Match(rel, false) {
			isOrphan = true
		}

		if !isOrphan {
			continue
		}

		res.Orphans = append(res.Orphans, PruneItem{
			Key:     obj.Key,
			RelPath: rel,
			Size:    obj.Size,
		})
		res.TotalBytes += obj.Size

		if opts.DryRun {
			continue
		}

		if err := opts.Store.DeleteObject(ctx, obj.Key); err != nil {
			res.Errors++
			res.ErrorMessages = append(res.ErrorMessages, fmt.Sprintf("%s: %v", rel, err))
			continue
		}
		res.Deleted++

		if opts.State != nil {
			if err := opts.State.DeleteFile(ctx, opts.Target.Name, rel); err != nil {
				res.Errors++
				res.ErrorMessages = append(res.ErrorMessages, fmt.Sprintf("%s: delete state: %v", rel, err))
			}
			if err := opts.State.DeleteRetry(ctx, opts.Target.Name, rel); err != nil {
				res.Errors++
				res.ErrorMessages = append(res.ErrorMessages, fmt.Sprintf("%s: delete retry: %v", rel, err))
			}
		}
	}

	return res, nil
}
