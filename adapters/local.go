package adapters

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gabriel-vasile/mimetype"
)

//goland:noinspection SpellCheckingInspection
type localadapter struct {
	basePath       string
	dirVisibility  map[VisibilityMode]fs.FileMode
	fileVisibility map[VisibilityMode]fs.FileMode
}

type LocalWriteOptions struct {
	OpenMode       int
	FileVisibility VisibilityMode
	DirVisibility  VisibilityMode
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
	basePath, _ = filepath.Abs(basePath)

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

func (a *localadapter) resolvePath(pathName string) (string, error) {
	resolvedPath, _ := filepath.Abs(filepath.Join(a.basePath, pathName))
	if !strings.HasPrefix(resolvedPath, a.basePath) {
		return "", errors.New("path should be relative to adapter base path")
	}
	return resolvedPath, nil
}

func (a *localadapter) GetClient() *fs.FS {
	dirFs := os.DirFS(a.basePath)
	return &dirFs
}

func (a *localadapter) GetPublicUrl(_ context.Context, _ string, _ any) (*url.URL, http.Header, error) {
	return nil, nil, errors.ErrUnsupported
}

func (a *localadapter) GetTemporaryUrl(_ context.Context, path string, _ any) (*url.URL, http.Header, error) {
	tmpDir := os.TempDir()
	if len(path) == 0 {
		path = randomString(13)
	}
	return &url.URL{Path: filepath.Join(tmpDir, path)}, nil, nil
}

func (a *localadapter) ListContents(_ context.Context, path string, recursive bool) ([]string, error) {
	resolvedPath, err := a.resolvePath(path)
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
			// In the recursive call input is provided by program
			// It will not open the file path for ReadDir call
			recurseEntries, _ := a.ListContents(context.Background(), filepath.Join(path, entry.Name()), recursive)
			result = append(result, recurseEntries...)
		}
	}
	return result, nil
}

func (a *localadapter) Write(ctx context.Context, path string, content []byte, config *LocalWriteOptions) error {
	return a.WriteStream(ctx, path, bytes.NewBuffer(content), config)
}

func (a *localadapter) WriteStream(_ context.Context, path string, stream io.Reader, config *LocalWriteOptions) error {
	if stream == nil {
		return ErrNilReader
	}

	if config == nil {
		config = &LocalWriteOptions{}
	}
	if config.OpenMode == 0 {
		config.OpenMode = os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	}
	if len(config.DirVisibility) == 0 {
		config.DirVisibility = VisibilityPrivate
	} else if !validateVisibilityMode(config.DirVisibility) {
		return ErrInvalidVisibilityMode
	}
	if len(config.FileVisibility) == 0 {
		config.FileVisibility = VisibilityPrivate
	} else if !validateVisibilityMode(config.FileVisibility) {
		return ErrInvalidVisibilityMode
	}

	resolvedPath, err := a.resolvePath(path)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(resolvedPath), a.dirVisibility[config.DirVisibility]); err != nil {
		return err
	}

	file, err := os.OpenFile(resolvedPath, config.OpenMode, a.fileVisibility[config.FileVisibility])
	if err != nil {
		return err
	}
	defer func(file *os.File) {
		_ = file.Close()
	}(file)

	if _, err := io.Copy(file, stream); err != nil {
		return err
	} else {
		return nil
	}
}

func (a *localadapter) Read(_ context.Context, path string) ([]byte, error) {
	reader, err := a.ReadStream(context.Background(), path)
	if err != nil {
		return nil, err
	}
	defer func(reader io.ReadCloser) {
		_ = reader.Close()
	}(reader)

	// TODO: Find a way to mock the reader to return error
	if content, err := io.ReadAll(reader); err != nil { //coverage:ignore
		return nil, err
	} else {
		return content, nil
	}
}

func (a *localadapter) ReadStream(_ context.Context, path string) (io.ReadCloser, error) {
	if resolvedPath, err := a.resolvePath(path); err != nil {
		return nil, err
	} else if file, err := os.Open(resolvedPath); err != nil {
		return nil, err
	} else {
		return file, nil
	}
}

func (a *localadapter) Delete(_ context.Context, path string, recurse bool) error {
	resolvedPath, err := a.resolvePath(path)
	if err != nil {
		return err
	}

	if recurse {
		return os.RemoveAll(resolvedPath)
	}
	return os.Remove(resolvedPath)
}

func (a *localadapter) Copy(_ context.Context, sourcePath string, destPath string) error {
	resolvedPath, err := a.resolvePath(sourcePath)
	if err != nil {
		return err
	}

	if !filepath.IsAbs(destPath) {
		resolvedDestPath, err := a.resolvePath(destPath)
		if err != nil {
			return err
		}
		destPath = resolvedDestPath
	}

	if destPath == resolvedPath {
		return errors.New("copying to save file is not allowed")
	}

	// TODO: Use the source directory permissions
	err = os.MkdirAll(filepath.Dir(destPath), a.dirVisibility[VisibilityPublic])
	if err != nil {
		return err
	}

	srcFile, err := os.Open(resolvedPath)
	if err != nil {
		return err
	}
	defer func(srcFile *os.File) {
		_ = srcFile.Close()
	}(srcFile)

	dstFile, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY, a.fileVisibility[VisibilityPublic])
	if err != nil {
		return err
	}
	defer func(dstFile *os.File) {
		_ = dstFile.Close()
	}(dstFile)

	_, err = io.Copy(dstFile, srcFile)
	return err
}

func (a *localadapter) Move(_ context.Context, sourcePath string, destPath string) error {
	resolvedPath, err := a.resolvePath(sourcePath)
	if err != nil {
		return err
	}

	if !filepath.IsAbs(destPath) {
		resolvedDestPath, err := a.resolvePath(destPath)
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
	resolvedPath, err := a.resolvePath(path)
	if err != nil {
		return false, err
	}
	_, err = os.Stat(resolvedPath)
	return !os.IsNotExist(err), nil
}

func (a *localadapter) LastModified(_ context.Context, path string) (*time.Time, error) {
	resolvedPath, err := a.resolvePath(path)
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
	resolvedPath, err := a.resolvePath(path)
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
	reader, err := a.ReadStream(context.Background(), path)
	if err != nil {
		return "", err
	}
	defer func(reader io.ReadCloser) {
		_ = reader.Close()
	}(reader)

	// TODO: Find a way to mock the reader to return error
	if mimeType, err := mimetype.DetectReader(reader); err != nil { //coverage:ignore
		return "", err
	} else {
		return mimeType.String(), nil
	}
}

func (a *localadapter) ComputeChecksum(_ context.Context, path string, hasher hash.Hash) (string, error) {
	if hasher == nil {
		hasher = md5.New()
	}

	reader, err := a.ReadStream(context.Background(), path)
	if err != nil {
		return "", err
	}
	defer func(reader io.ReadCloser) {
		_ = reader.Close()
	}(reader)

	_, err = io.Copy(hasher, reader)
	if err != nil {
		return "", err
	}

	return hex.EncodeToString(hasher.Sum(nil)), nil
}

func (a *localadapter) Visibility(_ context.Context, path string) (VisibilityMode, error) {
	resolvedPath, err := a.resolvePath(path)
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
	resolvedPath, err := a.resolvePath(path)
	if err != nil {
		return err
	}
	if !validateVisibilityMode(visibility) {
		return ErrInvalidVisibilityMode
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
