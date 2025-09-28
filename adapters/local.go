package adapters

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gabriel-vasile/mimetype"
)

type localadapter struct {
	basePath       string
	dirVisibility  map[VisibilityMode]fs.FileMode
	fileVisibility map[VisibilityMode]fs.FileMode
}

type LocalWriteOptions struct {
	OpenMode int
	FileMode fs.FileMode
}

// NewLocalAdapter creates a new local filesystem adapter rooted at the specified base path.
//
// The function ensures the base path is absolute and exists as a directory. If a relative path is provided,
// it is converted to an absolute path. If the base path does not exist or is not a directory, an error is returned.
//
// Visibility modes for files and directories can be customized via the `visibility` parameter. If nil, default
// Unix permissions are used (private/public for files and directories, matching PHP Flysystem defaults).
//
// Parameters:
//   - basePath: The root directory for the adapter. Must exist and be a directory.
//   - visibility: Optional map specifying file and directory permissions for each visibility mode.
//
// Returns:
//   - LocalAdapter: The initialized adapter instance.
//   - error: Any error encountered during initialization (invalid path, not a directory, etc.).
func NewLocalAdapter(basePath string, visibility map[string]map[VisibilityMode]os.FileMode) (LocalAdapter, error) {
	if !filepath.IsAbs(basePath) {
		absBasePath, err := filepath.Abs(basePath)
		if err != nil {
			return nil, err
		}
		basePath = absBasePath
	}

	// basePath should exist, otherwise list contents won't work
	if stat, err := os.Stat(basePath); err != nil {
		return nil, err
	} else if !stat.IsDir() {
		return nil, errors.New("base path must be an existing directory")
	}

	var dirVisibility = make(map[VisibilityMode]fs.FileMode)
	var fileVisibility = make(map[VisibilityMode]fs.FileMode)

	// Default visibility modes copied from php flysystem
	// https://flysystem.thephpleague.com/docs/usage/unix-visibility/
	if visibility == nil {
		dirVisibility[VisibilityPrivate] = 0o700
		dirVisibility[VisibilityPublic] = 0o755
		fileVisibility[VisibilityPrivate] = 0o600
		fileVisibility[VisibilityPublic] = 0o644
	} else {
		dirVisibility = visibility["directory"]
		fileVisibility = visibility["file"]
	}

	return &localadapter{basePath: strings.TrimRight(basePath, string(os.PathSeparator)), dirVisibility: dirVisibility, fileVisibility: fileVisibility}, nil
}

func (a *localadapter) GetClient() *fs.FS {
	dirFs := os.DirFS(a.basePath)
	return &dirFs
}

func (a *localadapter) GetPublicUrl(_ context.Context, _ string, _ any) (string, error) {
	return "", errors.New("operation not supported")
}

func (a *localadapter) GetTemporaryUrl(_ context.Context, path string, _ any) (string, error) {
	tmpDir := os.TempDir()
	if len(path) == 0 {
		path = randomString(13)
	}
	return filepath.Join(tmpDir, path), nil
}

func (a *localadapter) ListContents(_ context.Context, path string, recursive bool) ([]string, error) {
	resolvedPath, err := resolvePath(a.basePath, path)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(resolvedPath)
	if err != nil {
		return nil, err
	}
	result := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			result = append(result, filepath.Join(resolvedPath, entry.Name()))
		} else if recursive {
			recurseEntries, err := a.ListContents(context.Background(), filepath.Join(path, entry.Name()), recursive)
			if err != nil {
				return nil, err
			}
			result = append(result, recurseEntries...)
		}
	}
	return result, nil
}

func (a *localadapter) Write(_ context.Context, path string, content []byte, options *LocalWriteOptions) error {
	var fileMode fs.FileMode
	var openMode int
	if options == nil {
		fileMode = a.fileVisibility[VisibilityPublic]
		// Copied from the definition of os.WriteFile
		openMode = os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	} else {
		fileMode = options.FileMode
		openMode = options.OpenMode
	}

	resolvedPath, err := resolvePath(a.basePath, path)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(resolvedPath), a.dirVisibility[VisibilityPublic]); err != nil {
		return err
	}

	file, err := os.OpenFile(resolvedPath, openMode, fileMode)
	if err != nil {
		return err
	}
	defer file.Close()

	_, err = file.Write(content)
	return err
}

func (a *localadapter) Read(_ context.Context, path string) ([]byte, error) {
	resolvedPath, err := resolvePath(a.basePath, path)
	if err != nil {
		return nil, err
	}
	file, err := os.Open(resolvedPath)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	buffer, err := io.ReadAll(file)
	if err != nil {
		return nil, err
	}

	return buffer, nil
}

func (a *localadapter) Delete(_ context.Context, path string, recurse bool) error {
	resolvedPath, err := resolvePath(a.basePath, path)
	if err != nil {
		return err
	}

	if recurse {
		return os.RemoveAll(resolvedPath)
	}
	return os.Remove(resolvedPath)
}

func (a *localadapter) Copy(_ context.Context, sourcePath string, destPath string) error {
	resolvedPath, err := resolvePath(a.basePath, sourcePath)
	if err != nil {
		return err
	}

	if !filepath.IsAbs(destPath) {
		resolvedDestPath, err := resolvePath(a.basePath, destPath)
		if err != nil {
			return err
		}
		destPath = resolvedDestPath
	}

	if destPath == resolvedPath {
		return errors.New("copying to save file is not allowed")
	}

	err = os.MkdirAll(filepath.Dir(destPath), a.dirVisibility[VisibilityPublic])
	if err != nil {
		return err
	}

	srcFile, err := os.Open(resolvedPath)
	if err != nil {
		return err
	}
	defer srcFile.Close()

	dstFile, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY, a.fileVisibility[VisibilityPublic])
	if err != nil {
		return err
	}
	defer dstFile.Close()

	_, err = io.Copy(dstFile, srcFile)
	return err
}

func (a *localadapter) Move(_ context.Context, sourcePath string, destPath string) error {
	resolvedPath, err := resolvePath(a.basePath, sourcePath)
	if err != nil {
		return err
	}

	if !filepath.IsAbs(destPath) {
		resolvedDestPath, err := resolvePath(a.basePath, destPath)
		if err != nil {
			return err
		}
		destPath = resolvedDestPath
	}

	err = os.MkdirAll(filepath.Dir(destPath), a.dirVisibility[VisibilityPublic])
	if err != nil {
		return err
	}

	return os.Rename(resolvedPath, destPath)
}

func (a *localadapter) Exists(_ context.Context, path string) (bool, error) {
	resolvedPath, err := resolvePath(a.basePath, path)
	if err != nil {
		return false, err
	}
	_, err = os.Stat(resolvedPath)
	return !os.IsNotExist(err), nil
}

func (a *localadapter) LastModified(_ context.Context, path string) (*time.Time, error) {
	resolvedPath, err := resolvePath(a.basePath, path)
	if err != nil {
		return nil, err
	}

	stat, err := os.Stat(resolvedPath)
	if err != nil {
		return nil, err
	}

	modTime := stat.ModTime()
	return &modTime, nil
}

func (a *localadapter) Size(_ context.Context, path string) (uint, error) {
	resolvedPath, err := resolvePath(a.basePath, path)
	if err != nil {
		return 0, err
	}

	stat, err := os.Stat(resolvedPath)
	if err != nil {
		return 0, err
	}

	return uint(stat.Size()), nil
}

func (a *localadapter) MimeType(_ context.Context, path string) (string, error) {
	resolvedPath, err := resolvePath(a.basePath, path)
	if err != nil {
		return "", err
	}

	_, err = os.Stat(resolvedPath)
	if err != nil {
		return "", err
	}

	mimeType, err := mimetype.DetectFile(resolvedPath)
	if err != nil {
		return "", err
	}
	return mimeType.String(), nil
}

func (a *localadapter) ComputeChecksum(_ context.Context, path string, hash hash.Hash) (string, error) {
	resolvedPath, err := resolvePath(a.basePath, path)
	if err != nil {
		return "", err
	}

	file, err := os.Open(resolvedPath)
	if err != nil {
		return "", err
	}

	_, err = io.Copy(hash, file)
	if err != nil {
		return "", err
	}

	return hex.EncodeToString(hash.Sum(nil)), nil
}

func (a *localadapter) Visibility(_ context.Context, path string) (VisibilityMode, error) {
	resolvedPath, err := resolvePath(a.basePath, path)
	if err != nil {
		return "", err
	}

	stat, err := os.Stat(resolvedPath)
	if err != nil {
		return "", err
	}

	mode := stat.Mode().Perm()

	if stat.IsDir() {
		for visibility, perm := range a.dirVisibility {
			if mode == perm {
				return visibility, nil
			}
		}
	} else {
		for visibility, perm := range a.fileVisibility {
			if mode == perm {
				return visibility, nil
			}
		}
	}

	return "", fmt.Errorf("unknown visibility")
}

func (a *localadapter) SetVisibility(_ context.Context, path string, visibility VisibilityMode) error {
	resolvedPath, err := resolvePath(a.basePath, path)
	if err != nil {
		return err
	}
	stat, err := os.Stat(resolvedPath)
	if err != nil {
		return err
	}
	if stat.IsDir() {
		return os.Chmod(resolvedPath, a.dirVisibility[visibility])
	}
	return os.Chmod(resolvedPath, a.fileVisibility[visibility])
}
