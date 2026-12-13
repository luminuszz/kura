package syncer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"filippo.io/age"
	"github.com/daviribeiro/kura/internal/config"
	"github.com/daviribeiro/kura/internal/crypto"
	"github.com/daviribeiro/kura/internal/s3client"
)

// RestoreOptions configures a remote-to-local restore operation.
type RestoreOptions struct {
	Target    config.TargetConfig
	Store     s3client.ObjectStore
	Identity  *age.X25519Identity
	Prefix    string
	OutputDir string // defaults to Target.LocalPath
	Force     bool
	DryRun    bool
}

// RestoreResult summarizes the outcome of a Restore call.
type RestoreResult struct {
	Downloaded       int
	SkippedIdentical int
	SkippedConflict  int
	Errors           int
	ErrorMessages    []string
}

// Restore downloads remote objects under Target.Prefix + opts.Prefix into OutputDir,
// decrypting age-encrypted objects when needed and avoiding overwriting modified local files unless Force is set.
func Restore(ctx context.Context, opts RestoreOptions) (*RestoreResult, error) {
	outputDir := opts.OutputDir
	if outputDir == "" {
		outputDir = opts.Target.LocalPath
	}

	listPrefix := buildRemoteKey(opts.Target.Prefix, opts.Prefix)
	objs, err := opts.Store.ListObjects(ctx, listPrefix)
	if err != nil {
		return nil, fmt.Errorf("list remote objects: %w", err)
	}

	basePrefix := strings.Trim(opts.Target.Prefix, "/")
	res := &RestoreResult{}

	for _, obj := range objs {
		if err := ctx.Err(); err != nil {
			return res, err
		}

		if strings.HasSuffix(obj.Key, "/") {
			continue
		}
		rel := obj.Key
		if basePrefix != "" {
			rel = strings.TrimPrefix(rel, basePrefix+"/")
		}
		if rel == "" {
			continue
		}
		if isUnsafeRelPath(rel) {
			res.Errors++
			res.ErrorMessages = append(res.ErrorMessages, fmt.Sprintf("%s: unsafe relative path", obj.Key))
			continue
		}

		destPath := filepath.Join(outputDir, filepath.FromSlash(rel))
		if _, statErr := os.Stat(destPath); statErr == nil {
			localHash, _, hashErr := crypto.HashFileSHA256(destPath)
			if hashErr != nil {
				res.Errors++
				res.ErrorMessages = append(res.ErrorMessages, fmt.Sprintf("%s: %v", rel, hashErr))
				continue
			}

			meta := obj
			if meta.PlaintextSHA256 == "" {
				headMeta, headErr := opts.Store.HeadObject(ctx, obj.Key)
				if headErr == nil && headMeta != nil {
					meta = *headMeta
				}
			}

			if meta.PlaintextSHA256 != "" && localHash == meta.PlaintextSHA256 {
				res.SkippedIdentical++
				continue
			}
			if !opts.Force {
				res.SkippedConflict++
				continue
			}
		} else if !errors.Is(statErr, os.ErrNotExist) {
			res.Errors++
			res.ErrorMessages = append(res.ErrorMessages, fmt.Sprintf("%s: %v", rel, statErr))
			continue
		}

		if opts.DryRun {
			res.Downloaded++
			continue
		}

		if err := downloadAndWrite(ctx, opts, obj.Key, destPath); err != nil {
			res.Errors++
			res.ErrorMessages = append(res.ErrorMessages, fmt.Sprintf("%s: %v", rel, err))
			continue
		}
		res.Downloaded++
	}

	return res, nil
}

func downloadAndWrite(ctx context.Context, opts RestoreOptions, key, destPath string) error {
	body, meta, err := opts.Store.GetObject(ctx, key)
	if err != nil {
		return err
	}
	defer body.Close()

	dir := filepath.Dir(destPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(dir, ".kura-restore-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()

	if meta.Encrypted {
		if opts.Identity == nil {
			return fmt.Errorf("object %q is encrypted but no age identity was provided", key)
		}
		if err := crypto.DecryptStream(tmp, body, opts.Identity); err != nil {
			return err
		}
	} else {
		if _, err := io.Copy(tmp, body); err != nil {
			return err
		}
	}

	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, destPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func isUnsafeRelPath(rel string) bool {
	if rel == "" || strings.HasPrefix(rel, "/") {
		return true
	}
	for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
		if seg == ".." {
			return true
		}
	}
	clean := filepath.Clean(filepath.FromSlash(rel))
	if clean == "." || clean == ".." || filepath.IsAbs(clean) || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return true
	}
	return false
}
