package adapters_test

import (
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"gitlab.com/tbhaxor/gofsx/adapters"
	"golang.org/x/sys/unix"
)

type errReader struct{}

func (e *errReader) Read(_ []byte) (int, error) { return 0, errors.New("copy fail") }
func (e *errReader) Close() error               { return nil }

var _ io.ReadCloser = &errReader{}
var _ hash.Hash = &errHasher{}

type errHasher struct{}

func (e errHasher) Write(_ []byte) (n int, err error) { return -1, errors.New("hash write error") }
func (e errHasher) Sum(_ []byte) []byte               { return nil }
func (e errHasher) Reset()                            {}
func (e errHasher) Size() int                         { return -1 }
func (e errHasher) BlockSize() int                    { return -1 }

func TestLocalAdapter(t *testing.T) {
	t.Run("should return error when path doesn't exist", func(t *testing.T) {
		nonExistingDir := filepath.Join(os.TempDir(), fmt.Sprintf("%d", rand.Int()), "non-existing")

		localAdapter, err := adapters.NewLocalAdapter(nonExistingDir, nil)
		assert.NotEmpty(t, err)
		assert.Empty(t, localAdapter)
	})

	t.Run("should return error when base is not a directory", func(t *testing.T) {
		filePathAsBase := filepath.Join(os.TempDir(), fmt.Sprintf("%d", rand.Int()))
		t.Cleanup(func() { _ = os.Remove(filePathAsBase) })
		assert.Empty(t, os.WriteFile(filePathAsBase, []byte{}, 0o644))

		localAdapter, err := adapters.NewLocalAdapter(filePathAsBase, nil)
		assert.NotEmpty(t, err)
		assert.Empty(t, localAdapter)
	})

	t.Run("should succeed with valid directory (absolute and relative)", func(t *testing.T) {
		tempDir := t.TempDir()

		adapterAbs, errAbs := adapters.NewLocalAdapter(tempDir, nil)
		assert.Empty(t, errAbs)
		assert.NotEmpty(t, adapterAbs)

		relPath, _ := filepath.Rel(".", tempDir)
		adapterRel, errRel := adapters.NewLocalAdapter(relPath, nil)
		assert.Empty(t, errRel)
		assert.NotEmpty(t, adapterRel)
	})

	t.Run("should use custom visibility map if provided", func(t *testing.T) {
		tempDir := t.TempDir()

		customVis := map[string]map[adapters.VisibilityMode]os.FileMode{
			"directory": {
				adapters.VisibilityPrivate: 0o700,
				adapters.VisibilityPublic:  0o755,
			},
			"file": {
				adapters.VisibilityPrivate: 0o600,
				adapters.VisibilityPublic:  0o644,
			},
		}
		adapter, err := adapters.NewLocalAdapter(tempDir, customVis)
		assert.Empty(t, err)
		assert.NotEmpty(t, adapter)
	})

	t.Run("PublicUrl", func(t *testing.T) {
		tempDir := t.TempDir()
		adapter, _ := adapters.NewLocalAdapter(tempDir, nil)

		t.Run("should return error as not supported", func(t *testing.T) {
			publicUrl, httpHeaders, err := adapter.GetPublicUrl(context.Background(), "somepath.png", nil)
			assert.Empty(t, publicUrl)
			assert.Empty(t, httpHeaders)
			assert.ErrorIs(t, err, errors.ErrUnsupported)
		})
	})

	t.Run("GetClient", func(t *testing.T) {
		adapter, _ := adapters.NewLocalAdapter(t.TempDir(), nil)

		t.Run("should return client", func(t *testing.T) {
			var client any = adapter.GetClient()
			assert.NotEmpty(t, client)
			_, ok := client.(*fs.FS)
			assert.True(t, ok)
		})
	})

	t.Run("GetTemporaryUrl", func(t *testing.T) {
		tempDir := t.TempDir()
		adapter, _ := adapters.NewLocalAdapter(tempDir, nil)

		t.Run("should return a temp file path with provided name", func(t *testing.T) {
			path, httpHeaders, err := adapter.GetTemporaryUrl(context.Background(), "myfile.tmp", nil)
			assert.Empty(t, err)
			assert.Empty(t, httpHeaders)
			assert.NotEmpty(t, path)
			assert.Equal(t, filepath.Join(os.TempDir(), "myfile.tmp"), path.Path)
		})

		t.Run("should return a temp file path with random name if empty", func(t *testing.T) {
			path, httpHeaders, err := adapter.GetTemporaryUrl(context.Background(), "", nil)
			assert.Empty(t, err)
			assert.Empty(t, httpHeaders)
			assert.NotEmpty(t, path)
			assert.True(t, strings.HasPrefix(path.Path, os.TempDir()))
		})
	})

	t.Run("ListContents", func(t *testing.T) {
		tempDir := t.TempDir()
		adapter, _ := adapters.NewLocalAdapter(tempDir, nil)

		t.Run("should list files in flat directory", func(t *testing.T) {
			expectedFilePaths := []string{"a.txt", "b.txt", "c.txt"}
			for _, expectedFilePath := range expectedFilePaths {
				_ = adapter.Write(context.Background(), expectedFilePath, []byte(expectedFilePath), nil)
			}

			actualFilePaths, err := adapter.ListContents(context.Background(), "", false)
			assert.Empty(t, err)
			assert.GreaterOrEqual(t, len(actualFilePaths), 3)
			for _, expectedFilePath := range expectedFilePaths {
				assert.Contains(t, actualFilePaths, filepath.Join(tempDir, expectedFilePath))
			}
		})

		t.Run("should list files recursively in nested directories", func(t *testing.T) {
			expectedFilePaths := []string{
				"root.txt",
				"sub1/a.txt",
				"sub1/sub2/b.txt",
			}
			for _, expectedFilePath := range expectedFilePaths {
				_ = adapter.Write(context.Background(), expectedFilePath, []byte(expectedFilePath), nil)
			}

			actualFilePaths, err := adapter.ListContents(context.Background(), "", true)
			assert.Empty(t, err)
			assert.GreaterOrEqual(t, len(actualFilePaths), 3)
			for _, expectedFilePath := range expectedFilePaths {
				assert.Contains(t, actualFilePaths, filepath.Join(tempDir, expectedFilePath))
			}
		})

		t.Run("should return empty for empty directory", func(t *testing.T) {
			emptyDir := filepath.Join(tempDir, "empty")
			_ = os.MkdirAll(emptyDir, 0o755)
			rel, _ := filepath.Rel(tempDir, emptyDir)

			contents, err := adapter.ListContents(context.Background(), rel, false)
			assert.Empty(t, err)
			assert.Empty(t, contents)
		})

		t.Run("should return error for non existing directory", func(t *testing.T) {
			_, err := adapter.ListContents(context.Background(), "nope", false)
			assert.NotEmpty(t, err)
		})

		t.Run("should return error for file path", func(t *testing.T) {
			_ = os.WriteFile(filepath.Join(tempDir, "file.txt"), []byte("file"), 0o644)

			_, err := adapter.ListContents(context.Background(), "file.txt", false)
			pathErr := new(fs.PathError)
			assert.ErrorAs(t, err, &pathErr)
			assert.Equal(t, "open", pathErr.Op)
			assert.Equal(t, unix.ENOTDIR, pathErr.Err)
		})

		t.Run("should list only files, not directories, in flat mode", func(t *testing.T) {
			_ = os.MkdirAll(filepath.Join(tempDir, "dir1"), 0o755)
			_ = os.WriteFile(filepath.Join(tempDir, "dir1", "file1.txt"), []byte("f1"), 0o644)
			_ = os.WriteFile(filepath.Join(tempDir, "file2.txt"), []byte("f2"), 0o644)

			actualFilePaths, err := adapter.ListContents(context.Background(), ".", false)
			assert.Empty(t, err)
			assert.GreaterOrEqual(t, len(actualFilePaths), 3)
			for _, actualFilePath := range actualFilePaths {
				info, err := os.Stat(actualFilePath)
				assert.Empty(t, err)
				assert.False(t, info.IsDir())
			}
		})

		t.Run("should return error outside base dir", func(t *testing.T) {
			files, err := adapter.ListContents(context.Background(), "..", false)
			assert.Empty(t, files)
			assert.EqualError(t, err, "path should be relative to adapter base path")
		})
	})

	t.Run("Write", func(t *testing.T) {
		tempDir := t.TempDir()
		adapter, _ := adapters.NewLocalAdapter(tempDir, nil)

		t.Run("should write to a valid file", func(t *testing.T) {
			err := adapter.Write(context.Background(), "writefile.txt", []byte("write test"), nil)
			assert.Empty(t, err)
			content, err := adapter.Read(context.Background(), "writefile.txt")
			assert.Empty(t, err)
			assert.Equal(t, []byte("write test"), content)
		})

		t.Run("should return error for file outside base path", func(t *testing.T) {
			err := adapter.Write(context.Background(), filepath.Join("..", "writefile.txt"), []byte("bad"), nil)
			assert.EqualError(t, err, "path should be relative to adapter base path")
			exists, _ := adapter.Exists(context.Background(), filepath.Join("..", "writefile.txt"))
			assert.False(t, exists)
		})

		t.Run("should write to non existing sub directory", func(t *testing.T) {
			err := adapter.Write(context.Background(), "subdir/notfound/file.txt", []byte("fail"), nil)
			assert.Empty(t, err)
			exists, _ := adapter.Exists(context.Background(), "subdir/notfound/file.txt")
			assert.True(t, exists)
		})

		t.Run("should use default values for config when nil or empty values are provided", func(t *testing.T) {
			err := adapter.Write(context.Background(), "default-opts/default-opts.txt", []byte("default"), nil)
			assert.Empty(t, err)
			stat, err := os.Stat(filepath.Join(tempDir, "default-opts"))
			assert.Empty(t, err)
			assert.Equal(t, fs.FileMode(0o700), stat.Mode().Perm())
			stat, err = os.Stat(filepath.Join(tempDir, "default-opts", "default-opts.txt"))
			assert.Empty(t, err)
			assert.Equal(t, fs.FileMode(0o600), stat.Mode())

			err = adapter.Write(context.Background(), "empty-opts/empty-opts.txt", []byte("default"), &adapters.LocalWriteOptions{})
			assert.Empty(t, err)
			stat, err = os.Stat(filepath.Join(tempDir, "empty-opts"))
			assert.Empty(t, err)
			assert.Equal(t, fs.FileMode(0o700), stat.Mode().Perm())
			stat, err = os.Stat(filepath.Join(tempDir, "empty-opts", "empty-opts.txt"))
			assert.Empty(t, err)
			assert.Equal(t, fs.FileMode(0o600), stat.Mode())
		})

		t.Run("should use provided config", func(t *testing.T) {
			// Append does not work on non-existing files, thus confirming the function uses this option
			err := adapter.Write(context.Background(), "valid-config.txt", []byte("hello world"), &adapters.LocalWriteOptions{
				OpenMode: os.O_APPEND,
			})
			assert.ErrorIs(t, err, os.ErrNotExist)

			err = adapter.Write(context.Background(), "valid-config/valid-config.txt", []byte("hello world"), &adapters.LocalWriteOptions{
				FileVisibility: adapters.VisibilityPublic,
				DirVisibility:  adapters.VisibilityPublic,
			})
			assert.Empty(t, err)
			stat, err := os.Stat(filepath.Join(tempDir, "valid-config"))
			assert.Empty(t, err)
			assert.Equal(t, fs.FileMode(0o755), stat.Mode().Perm())
			stat, err = os.Stat(filepath.Join(tempDir, "valid-config", "valid-config.txt"))
			assert.Empty(t, err)
			assert.Equal(t, fs.FileMode(0o644), stat.Mode())
		})

		t.Run("should return error when open mode is invalid", func(t *testing.T) {
			// FIXME: Test in linux and implement the fix or remove it
			t.Skip("this works on osx but not on linux")
			err := adapter.Write(context.Background(), "hello.txt", []byte("hello world"), &adapters.LocalWriteOptions{
				OpenMode: -100,
			})
			pathErr := new(fs.PathError)
			assert.ErrorAs(t, err, &pathErr)
			assert.Equal(t, "open", pathErr.Op)
			assert.Equal(t, unix.EINVAL, pathErr.Err)
		})

		t.Run("should return error when visibility mode is invalid", func(t *testing.T) {
			err := adapter.Write(context.Background(), randomKey(), []byte("hello"), &adapters.LocalWriteOptions{
				FileVisibility: adapters.VisibilityMode(randomKey()),
			})
			assert.ErrorIs(t, err, adapters.ErrInvalidVisibilityMode)
			err = adapter.Write(context.Background(), randomKey(), []byte("hello"), &adapters.LocalWriteOptions{
				DirVisibility: adapters.VisibilityMode(randomKey()),
			})
			assert.ErrorIs(t, err, adapters.ErrInvalidVisibilityMode)
		})
	})

	t.Run("WriteStream", func(t *testing.T) {
		tempDir := t.TempDir()
		adapter, _ := adapters.NewLocalAdapter(tempDir, nil)

		t.Run("should write to a valid file", func(t *testing.T) {
			err := adapter.WriteStream(context.Background(), "writefile.txt", strings.NewReader("write test"), nil)
			assert.Empty(t, err)
			content, err := adapter.Read(context.Background(), "writefile.txt")
			assert.Empty(t, err)
			assert.Equal(t, []byte("write test"), content)
		})

		t.Run("should return error for file outside base path", func(t *testing.T) {
			err := adapter.WriteStream(context.Background(), filepath.Join("..", "writefile.txt"), strings.NewReader("bad"), nil)
			assert.EqualError(t, err, "path should be relative to adapter base path")
		})

		t.Run("should write to non existing subdir", func(t *testing.T) {
			err := adapter.WriteStream(context.Background(), "subdir/notfound/file.txt", strings.NewReader("fail"), nil)
			assert.Empty(t, err)
			exists, _ := adapter.Exists(context.Background(), "subdir/notfound/file.txt")
			assert.True(t, exists)
		})

		t.Run("should return error when stream is nil", func(t *testing.T) {
			err := adapter.WriteStream(context.Background(), "invalidstream.txt", nil, nil)
			assert.ErrorIs(t, err, adapters.ErrNilReader)
		})

		t.Run("should use default values for config when nil or empty values are provided", func(t *testing.T) {
			err := adapter.WriteStream(context.Background(), "default-opts/default-opts.txt", strings.NewReader("default"), nil)
			assert.Empty(t, err)
			stat, err := os.Stat(filepath.Join(tempDir, "default-opts"))
			assert.Empty(t, err)
			assert.Equal(t, fs.FileMode(0o700), stat.Mode().Perm())
			stat, err = os.Stat(filepath.Join(tempDir, "default-opts", "default-opts.txt"))
			assert.Empty(t, err)
			assert.Equal(t, fs.FileMode(0o600), stat.Mode())

			err = adapter.WriteStream(context.Background(), "empty-opts/empty-opts.txt", strings.NewReader("default"), &adapters.LocalWriteOptions{})
			assert.Empty(t, err)
			stat, err = os.Stat(filepath.Join(tempDir, "empty-opts"))
			assert.Empty(t, err)
			assert.Equal(t, fs.FileMode(0o700), stat.Mode().Perm())
			stat, err = os.Stat(filepath.Join(tempDir, "empty-opts", "empty-opts.txt"))
			assert.Empty(t, err)
			assert.Equal(t, fs.FileMode(0o600), stat.Mode())
		})

		t.Run("should use provided config", func(t *testing.T) {
			// Append does not work on non-existing files, thus confirming the function uses this option
			err := adapter.WriteStream(context.Background(), "valid-config.txt", strings.NewReader("hello world"), &adapters.LocalWriteOptions{
				OpenMode: os.O_APPEND,
			})
			assert.ErrorIs(t, err, os.ErrNotExist)

			err = adapter.WriteStream(context.Background(), "valid-config/valid-config.txt", strings.NewReader("hello world"), &adapters.LocalWriteOptions{
				FileVisibility: adapters.VisibilityPublic,
				DirVisibility:  adapters.VisibilityPublic,
			})
			assert.Empty(t, err)
			stat, err := os.Stat(filepath.Join(tempDir, "valid-config"))
			assert.Empty(t, err)
			assert.Equal(t, fs.FileMode(0o755), stat.Mode().Perm())
			stat, err = os.Stat(filepath.Join(tempDir, "valid-config", "valid-config.txt"))
			assert.Empty(t, err)
			assert.Equal(t, fs.FileMode(0o644), stat.Mode())
		})

		t.Run("should return error when open mode is invalid", func(t *testing.T) {
			// FIXME: Test in linux and implement the fix or remove it
			t.Skip("this works on osx but not on linux")
			err := adapter.WriteStream(context.Background(), "hello.txt", strings.NewReader("hello world"), &adapters.LocalWriteOptions{
				OpenMode: -100,
			})
			pathErr := new(fs.PathError)
			assert.ErrorAs(t, err, &pathErr)
			assert.Equal(t, "open", pathErr.Op)
			assert.Equal(t, unix.EINVAL, pathErr.Err)
		})

		t.Run("should return error when visibility mode is invalid", func(t *testing.T) {
			err := adapter.WriteStream(context.Background(), randomKey(), strings.NewReader("hello"), &adapters.LocalWriteOptions{
				FileVisibility: adapters.VisibilityMode(randomKey()),
			})
			assert.ErrorIs(t, err, adapters.ErrInvalidVisibilityMode)
			err = adapter.WriteStream(context.Background(), randomKey(), strings.NewReader("hello"), &adapters.LocalWriteOptions{
				DirVisibility: adapters.VisibilityMode(randomKey()),
			})
			assert.ErrorIs(t, err, adapters.ErrInvalidVisibilityMode)
		})

		t.Run("should return error when one of parent directory is not accessible", func(t *testing.T) {
			_ = os.Mkdir(filepath.Join(tempDir, "ro-dir"), 0o500)

			err := adapter.WriteStream(context.Background(), "ro-dir/sub/file.txt", strings.NewReader("x"), nil)
			pathErr := new(fs.PathError)
			assert.ErrorAs(t, err, &pathErr)
			assert.Equal(t, "mkdir", pathErr.Op)
			assert.Equal(t, unix.EACCES, pathErr.Err)

			err = adapter.WriteStream(context.Background(), "ro-dir/file.txt", strings.NewReader("x"), nil)
			assert.ErrorAs(t, err, &pathErr)
			assert.Equal(t, "open", pathErr.Op)
			assert.Equal(t, unix.EACCES, pathErr.Err)
		})

		t.Run("should return error when io.Copy fails", func(t *testing.T) {
			err := adapter.WriteStream(context.Background(), "err-copy.txt", &errReader{}, nil)
			assert.EqualError(t, err, "copy fail")
		})
	})

	t.Run("Read", func(t *testing.T) {
		tempDir := t.TempDir()
		adapter, _ := adapters.NewLocalAdapter(tempDir, nil)

		t.Run("should pass for an existing file", func(t *testing.T) {
			_ = adapter.Write(context.Background(), "readfile.txt", []byte("read test"), nil)

			content, err := adapter.Read(context.Background(), "readfile.txt")
			assert.Empty(t, err)
			assert.Equal(t, []byte("read test"), content)
		})

		t.Run("should return error for non existing file", func(t *testing.T) {
			_, err := adapter.Read(context.Background(), "doesnotexist.txt")
			assert.ErrorIs(t, err, fs.ErrNotExist)
		})

		t.Run("should return error for outside base path", func(t *testing.T) {
			_, err := adapter.Read(context.Background(), "../outside.txt")
			assert.EqualError(t, err, "path should be relative to adapter base path")
		})
	})

	t.Run("ReadStream", func(t *testing.T) {
		tempDir := t.TempDir()
		adapter, _ := adapters.NewLocalAdapter(tempDir, nil)

		t.Run("should read an existing file", func(t *testing.T) {
			_ = adapter.Write(context.Background(), "readfile.txt", []byte("read test"), nil)

			reader, err := adapter.ReadStream(context.Background(), "readfile.txt")
			assert.Empty(t, err)
			defer func(reader io.ReadCloser) {
				_ = reader.Close()
			}(reader)

			content, err := io.ReadAll(reader)
			assert.Empty(t, err)
			assert.Equal(t, []byte("read test"), content)
		})

		t.Run("should return error for non existing file", func(t *testing.T) {
			_, err := adapter.ReadStream(context.Background(), "doesnotexist.txt")
			assert.ErrorIs(t, err, fs.ErrNotExist)
		})

		t.Run("should return error for outside base path", func(t *testing.T) {
			_, err := adapter.ReadStream(context.Background(), "../outside.txt")
			assert.EqualError(t, err, "path should be relative to adapter base path")
		})
	})

	t.Run("Delete", func(t *testing.T) {
		tempDir := t.TempDir()
		adapter, _ := adapters.NewLocalAdapter(tempDir, nil)

		t.Run("should delete an existing file", func(t *testing.T) {
			_ = adapter.Write(context.Background(), "deletefile.txt", []byte("deletable"), nil)

			err := adapter.Delete(context.Background(), "deletefile.txt", false)
			assert.Empty(t, err)
			exists, _ := adapter.Exists(context.Background(), "deletefile.txt")
			assert.False(t, exists)
		})

		t.Run("should not error deleting non existing file", func(t *testing.T) {
			err := adapter.Delete(context.Background(), "doesnotexist.txt", false)
			pathErr := new(fs.PathError)
			assert.ErrorAs(t, err, &pathErr)
			assert.Equal(t, "remove", pathErr.Op)
			assert.Equal(t, unix.ENOENT, pathErr.Err)
		})

		t.Run("should delete a directory recursively", func(t *testing.T) {
			baseDir := randomKey()
			_ = adapter.Write(context.Background(), baseDir+"/file.txt", []byte("hello"), nil)
			_ = adapter.Write(context.Background(), baseDir+"/subdir/file.txt", []byte("hello"), nil)

			err := adapter.Delete(context.Background(), baseDir, true)
			assert.Empty(t, err)
			exists, _ := adapter.Exists(context.Background(), baseDir+"/file.txt")
			assert.False(t, exists)
			exists, _ = adapter.Exists(context.Background(), baseDir+"subdir/file.txt")
			assert.False(t, exists)
		})

		t.Run("should return error deleting outside base path", func(t *testing.T) {
			err := adapter.Delete(context.Background(), "../outside.txt", false)
			assert.EqualError(t, err, "path should be relative to adapter base path")
		})
	})

	t.Run("Move", func(t *testing.T) {
		tempDir := t.TempDir()
		adapter, _ := adapters.NewLocalAdapter(tempDir, nil)

		t.Run("should move an existing file to a new file", func(t *testing.T) {
			_ = adapter.Write(context.Background(), "source.txt", []byte("hello"), nil)

			exists, _ := adapter.Exists(context.Background(), "source.txt")
			assert.True(t, exists)
			exists, _ = adapter.Exists(context.Background(), "dest.txt")
			assert.False(t, exists)
			err := adapter.Move(context.Background(), "source.txt", "dest.txt")
			assert.Empty(t, err)
			exists, _ = adapter.Exists(context.Background(), "dest.txt")
			assert.True(t, exists)
			exists, _ = adapter.Exists(context.Background(), "source.txt")
			assert.False(t, exists)
		})

		t.Run("should move to a nested directory while creating parents", func(t *testing.T) {
			_ = adapter.Write(context.Background(), "source.txt", []byte("hello"), nil)

			exists, _ := adapter.Exists(context.Background(), "source.txt")
			assert.True(t, exists)
			exists, _ = adapter.Exists(context.Background(), "nested/dest.txt")
			assert.False(t, exists)
			err := adapter.Move(context.Background(), "source.txt", "nested/dest.txt")
			assert.Empty(t, err)
			exists, _ = adapter.Exists(context.Background(), "nested/dest.txt")
			assert.True(t, exists)
			exists, _ = adapter.Exists(context.Background(), "source.txt")
			assert.False(t, exists)
		})

		t.Run("should return error moving non existing source file", func(t *testing.T) {
			err := adapter.Move(context.Background(), randomKey(), "dst3.txt")
			assert.ErrorIs(t, err, os.ErrNotExist)
		})

		t.Run("should return error moving to destination outside base path", func(t *testing.T) {
			_ = adapter.Write(context.Background(), "source.txt", []byte("hello"), nil)

			err := adapter.Move(context.Background(), "source.txt", "../outside.txt")
			assert.EqualError(t, err, "path should be relative to adapter base path")
		})

		t.Run("should return error moving from source outside base path", func(t *testing.T) {
			err := adapter.Move(context.Background(), "../outside.txt", "dst4.txt")
			assert.EqualError(t, err, "path should be relative to adapter base path")
		})

		t.Run("should move to self as nop", func(t *testing.T) {
			_ = adapter.Write(context.Background(), "source.txt", []byte("hello"), nil)

			err := adapter.Move(context.Background(), "source.txt", "source.txt")
			assert.Empty(t, err)
		})

		t.Run("should overwrite destination if exists", func(t *testing.T) {
			_ = adapter.Write(context.Background(), "source.txt", []byte("hello-source"), nil)
			_ = adapter.Write(context.Background(), "dest.txt", []byte("hello-dest"), nil)

			exists, _ := adapter.Exists(context.Background(), "source.txt")
			assert.True(t, exists)
			exists, _ = adapter.Exists(context.Background(), "dest.txt")
			assert.True(t, exists)
			err := adapter.Move(context.Background(), "source.txt", "dest.txt")
			assert.Empty(t, err)
			exists, _ = adapter.Exists(context.Background(), "dest.txt")
			assert.True(t, exists)
			exists, _ = adapter.Exists(context.Background(), "source.txt")
			assert.False(t, exists)
			content, _ := adapter.Read(context.Background(), "dest.txt")
			assert.Equal(t, []byte("hello-source"), content)
		})

		t.Run("should move a directory", func(t *testing.T) {
			_ = adapter.Write(context.Background(), "movable-dir/source.txt", []byte("hello-source"), nil)

			exists, _ := adapter.Exists(context.Background(), "movable-dir/source.txt")
			assert.True(t, exists)
			exists, _ = adapter.Exists(context.Background(), "moved-dir/source.txt")
			assert.False(t, exists)
			err := adapter.Move(context.Background(), "movable-dir", "moved-dir")
			assert.Empty(t, err)
			exists, _ = adapter.Exists(context.Background(), "moved-dir/source.txt")
			assert.True(t, exists)
			exists, _ = adapter.Exists(context.Background(), "movable-dir/source.txt")
			assert.False(t, exists)

		})

		t.Run("should move a symlink not target", func(t *testing.T) {
			_ = adapter.Write(context.Background(), "target.txt", []byte("symlinked"), nil)
			_ = os.Symlink("target.txt", filepath.Join(tempDir, "target-symlinked.txt"))

			err := adapter.Move(context.Background(), "target-symlinked.txt", "target-moved.txt")
			assert.Empty(t, err)
			_, err = os.Lstat(filepath.Join(tempDir, "target-symlinked.txt"))
			assert.ErrorIs(t, err, os.ErrNotExist)
			// The moved file should still be a symlink
			info, err := os.Lstat(filepath.Join(tempDir, "target-moved.txt"))
			assert.Empty(t, err)
			assert.True(t, info.Mode()&os.ModeSymlink != 0)
		})

		t.Run("should return error when parent directories creation fails", func(t *testing.T) {
			_ = adapter.Write(context.Background(), "file.txt", []byte("hello"), nil)
			_ = os.MkdirAll(filepath.Join(tempDir, "eperm-dir"), 0o400)

			err := adapter.Move(context.Background(), "file.txt", "eperm-dir/eperm-subdir/file.txt")
			pathErr := new(fs.PathError)
			assert.ErrorAs(t, err, &pathErr)
			assert.Equal(t, "mkdir", pathErr.Op)
			assert.Equal(t, unix.EACCES, pathErr.Err)
		})
	})

	t.Run("Copy", func(t *testing.T) {
		tempDir := t.TempDir()
		adapter, _ := adapters.NewLocalAdapter(tempDir, nil)

		t.Run("should not return error for existing file with different file name", func(t *testing.T) {
			_ = adapter.Write(context.Background(), "source.txt", []byte("hello world"), nil)

			exists, _ := adapter.Exists(context.Background(), "source.txt")
			assert.True(t, exists)
			exists, _ = adapter.Exists(context.Background(), "dest.txt")
			assert.False(t, exists)
			err := adapter.Copy(context.Background(), "source.txt", "dest.txt")
			assert.Empty(t, err)
			exists, _ = adapter.Exists(context.Background(), "source.txt")
			assert.True(t, exists)
			exists, _ = adapter.Exists(context.Background(), "dest.txt")
			assert.True(t, exists)
			content, _ := adapter.Read(context.Background(), "dest.txt")
			assert.Equal(t, []byte("hello world"), content)
		})

		t.Run("should create parent directories when required", func(t *testing.T) {
			_ = adapter.Write(context.Background(), "source.txt", []byte("deep copy"), nil)

			err := adapter.Copy(context.Background(), "source.txt", "deep/nested/dest.txt")
			assert.Empty(t, err)
			content, err := adapter.Read(context.Background(), "deep/nested/dest.txt")
			assert.Empty(t, err)
			assert.Equal(t, []byte("deep copy"), content)
		})

		t.Run("should return error copying non-existent source file", func(t *testing.T) {
			err := adapter.Copy(context.Background(), "nope.txt", "dst3.txt")
			pathErr := new(os.PathError)
			assert.ErrorAs(t, err, &pathErr)
			assert.Equal(t, "open", pathErr.Op)
			assert.Equal(t, unix.ENOENT, pathErr.Err)
		})

		t.Run("should return error copying to destination outside base path", func(t *testing.T) {
			_ = adapter.Write(context.Background(), "src3.txt", []byte("bad dst"), nil)

			err := adapter.Copy(context.Background(), "src3.txt", "../outside.txt")
			assert.EqualError(t, err, "path should be relative to adapter base path")
		})

		t.Run("should return error copying from source outside base path", func(t *testing.T) {
			err := adapter.Copy(context.Background(), "../outside.txt", "dst4.txt")
			assert.EqualError(t, err, "path should be relative to adapter base path")
		})

		t.Run("should return error copying to the same file", func(t *testing.T) {
			_ = adapter.Write(context.Background(), "samefile.txt", []byte("same"), nil)
			err := adapter.Copy(context.Background(), "samefile.txt", "samefile.txt")
			assert.EqualError(t, err, "copying to save file is not allowed")
		})

		t.Run("should return error when parent directories creation fails", func(t *testing.T) {
			_ = adapter.Write(context.Background(), "file.txt", []byte("hello"), nil)
			_ = os.MkdirAll(filepath.Join(tempDir, "eperm-dir"), 0o400)

			err := adapter.Copy(context.Background(), "file.txt", "eperm-dir/eperm-subdir/file.txt")
			pathErr := new(fs.PathError)
			assert.ErrorAs(t, err, &pathErr)
			assert.Equal(t, "mkdir", pathErr.Op)
			assert.Equal(t, unix.EACCES, pathErr.Err)
		})

		t.Run("should return error when unable to open destination file", func(t *testing.T) {
			_ = adapter.Write(context.Background(), "file.txt", []byte("hello"), nil)
			_ = os.MkdirAll(filepath.Join(tempDir, "eperm-dir"), 0o400)

			err := adapter.Copy(context.Background(), "file.txt", "eperm-dir/file.txt")
			pathErr := new(fs.PathError)
			assert.ErrorAs(t, err, &pathErr)
			assert.Equal(t, "open", pathErr.Op)
			assert.Equal(t, unix.EACCES, pathErr.Err)
		})
	})

	t.Run("Exists", func(t *testing.T) {
		tempDir := t.TempDir()
		adapter, _ := adapters.NewLocalAdapter(tempDir, nil)

		t.Run("should return true for existing file", func(t *testing.T) {
			_ = adapter.Write(context.Background(), "exists.txt", []byte("exists"), nil)

			exists, err := adapter.Exists(context.Background(), "exists.txt")
			assert.Empty(t, err)
			assert.True(t, exists)
		})

		t.Run("should return false for non existing file", func(t *testing.T) {
			exists, err := adapter.Exists(context.Background(), "nope.txt")
			assert.Empty(t, err)
			assert.False(t, exists)
		})

		t.Run("should return error for outside base path", func(t *testing.T) {
			_, err := adapter.Exists(context.Background(), "../outside.txt")
			assert.EqualError(t, err, "path should be relative to adapter base path")
		})
	})

	t.Run("LastModified", func(t *testing.T) {
		tempDir := t.TempDir()
		adapter, _ := adapters.NewLocalAdapter(tempDir, nil)

		t.Run("should return mod time for existing file", func(t *testing.T) {
			_ = adapter.Write(context.Background(), "modappend.txt", []byte("first"), nil)

			oldModTime, err := adapter.LastModified(context.Background(), "modappend.txt")
			assert.Empty(t, err)
			assert.NotEmpty(t, oldModTime)

			// Wait a bit to ensure mod time changes
			time.Sleep(2 * time.Second)

			_ = adapter.Write(context.Background(), "modappend.txt", []byte("second"), &adapters.LocalWriteOptions{
				OpenMode: os.O_APPEND | os.O_WRONLY,
			})

			newModTime, err := adapter.LastModified(context.Background(), "modappend.txt")
			assert.Empty(t, err)
			assert.NotEmpty(t, newModTime)
			assert.True(t, newModTime.After(*oldModTime))
		})

		t.Run("should return error for non existing file", func(t *testing.T) {
			modTime, err := adapter.LastModified(context.Background(), "nope.txt")
			assert.Empty(t, modTime)
			pathErr := new(fs.PathError)
			assert.ErrorAs(t, err, &pathErr)
			assert.Equal(t, "stat", pathErr.Op)
			assert.Equal(t, unix.ENOENT, pathErr.Err)
		})

		t.Run("should return error when file is outside base dir", func(t *testing.T) {
			modTime, err := adapter.LastModified(context.Background(), "../file.txt")
			assert.Empty(t, modTime)
			assert.EqualError(t, err, "path should be relative to adapter base path")
		})
	})

	t.Run("Size", func(t *testing.T) {
		tempDir := t.TempDir()
		adapter, _ := adapters.NewLocalAdapter(tempDir, nil)

		t.Run("should return size for existing file", func(t *testing.T) {
			_ = adapter.Write(context.Background(), "size.txt", []byte("hello world"), nil)

			size, err := adapter.Size(context.Background(), "size.txt")
			assert.Empty(t, err)
			assert.Equal(t, uint(11), size)
		})

		t.Run("should return error for non-existent file", func(t *testing.T) {
			size, err := adapter.Size(context.Background(), "nope.txt")
			assert.Zero(t, size)
			pathErr := new(os.PathError)
			assert.ErrorAs(t, err, &pathErr)
			assert.Equal(t, "stat", pathErr.Op)
			assert.Equal(t, unix.ENOENT, pathErr.Err)
		})

		t.Run("should return error when path is outside base dir", func(t *testing.T) {
			size, err := adapter.Size(context.Background(), "../file.txt")
			assert.Zero(t, size)
			assert.EqualError(t, err, "path should be relative to adapter base path")
		})
	})

	t.Run("MimeType", func(t *testing.T) {
		tempDir := t.TempDir()
		adapter, _ := adapters.NewLocalAdapter(tempDir, nil)

		t.Run("should return mime for existing file", func(t *testing.T) {
			_ = adapter.Write(context.Background(), "file.txt", []byte("plain text"), nil)
			response, _ := http.Get("https://ontheline.trincoll.edu/images/bookdown/sample-local-pdf.pdf")
			defer func(Body io.ReadCloser) {
				_ = Body.Close()
			}(response.Body)
			_ = adapter.WriteStream(context.Background(), "file.pdf", response.Body, nil)

			mimeType, err := adapter.MimeType(context.Background(), "file.txt")
			assert.Empty(t, err)
			assert.Regexp(t, `^text/plain`, mimeType)

			mimeType, err = adapter.MimeType(context.Background(), "file.pdf")
			assert.Empty(t, err)
			assert.Regexp(t, `^application/pdf`, mimeType)
		})

		t.Run("should return error for non existing file", func(t *testing.T) {
			mimeType, err := adapter.MimeType(context.Background(), "nope.txt")
			assert.Empty(t, mimeType)
			pathErr := new(os.PathError)
			assert.ErrorAs(t, err, &pathErr)
			assert.Equal(t, "open", pathErr.Op)
			assert.Equal(t, unix.ENOENT, pathErr.Err)
		})

		t.Run("should return error when file is outside base dir", func(t *testing.T) {
			mimeType, err := adapter.MimeType(context.Background(), "../file.txt")
			assert.Empty(t, mimeType)
			assert.EqualError(t, err, "path should be relative to adapter base path")
		})
	})

	t.Run("ComputeChecksum", func(t *testing.T) {
		tempDir := t.TempDir()
		adapter, _ := adapters.NewLocalAdapter(tempDir, nil)

		t.Run("should return checksum for existing file", func(t *testing.T) {
			_ = adapter.Write(context.Background(), "checksum.txt", []byte("checksum"), nil)
			hashers := map[string]hash.Hash{
				"md5":    md5.New(),
				"sha1":   sha1.New(),
				"sha256": sha256.New(),
			}

			for name, hasher := range hashers {
				hasher.Write([]byte("checksum"))
				expectedDigest := hex.EncodeToString(hasher.Sum(nil))
				hasher.Reset()

				cs, err := adapter.ComputeChecksum(context.Background(), "checksum.txt", hasher)
				assert.Emptyf(t, err, "failed to get empty error for %s hasher", name)
				assert.Equalf(t, expectedDigest, cs, "failed to match checksum for %s hasher", name)
			}
		})

		t.Run("should return error for non existing file", func(t *testing.T) {
			cs, err := adapter.ComputeChecksum(context.Background(), "nope.txt", nil)
			assert.Empty(t, cs)
			pathErr := new(fs.PathError)
			assert.ErrorAs(t, err, &pathErr)
			assert.Equal(t, "open", pathErr.Op)
			assert.Equal(t, unix.ENOENT, pathErr.Err)
		})

		t.Run("should use md5 hasher when nil is sent", func(t *testing.T) {
			_ = adapter.Write(context.Background(), "nil-hasher.txt", []byte("nil hasher"), nil)
			hasher := md5.New()
			hasher.Write([]byte("nil hasher"))
			expectedDigest := hex.EncodeToString(hasher.Sum(nil))

			cs, err := adapter.ComputeChecksum(context.Background(), "nil-hasher.txt", nil)
			assert.Empty(t, err)
			assert.Equal(t, expectedDigest, cs)
		})

		t.Run("should return error when io copying fails", func(t *testing.T) {
			_ = adapter.Write(context.Background(), "io-copy-fail.txt", []byte("hello"), nil)

			cs, err := adapter.ComputeChecksum(context.Background(), "io-copy-fail.txt", &errHasher{})
			assert.Empty(t, cs)
			assert.EqualError(t, err, "hash write error")
		})
	})

	t.Run("Visibility", func(t *testing.T) {
		tempDir := t.TempDir()
		adapter, _ := adapters.NewLocalAdapter(tempDir, nil)

		t.Run("should return the valid value for existing file or folder", func(t *testing.T) {
			_ = adapter.Write(context.Background(), "vis/vis.txt", []byte("vis"), nil)

			vis, err := adapter.Visibility(context.Background(), "vis/vis.txt")
			assert.Empty(t, err)
			assert.Equal(t, adapters.VisibilityPrivate, vis)

			_ = adapter.SetVisibility(context.Background(), "vis/vis.txt", adapters.VisibilityPublic)
			vis, err = adapter.Visibility(context.Background(), "vis/vis.txt")
			assert.Empty(t, err)
			assert.Equal(t, adapters.VisibilityPublic, vis)

			vis, err = adapter.Visibility(context.Background(), "vis")
			assert.Empty(t, err)
			assert.Equal(t, adapters.VisibilityPrivate, vis)
		})

		t.Run("should return error if file perm does not match with constructor", func(t *testing.T) {
			_ = os.WriteFile(filepath.Join(tempDir, "vis2.txt"), []byte("vis"), 0o100)

			vis, err := adapter.Visibility(context.Background(), "vis2.txt")
			assert.Empty(t, vis)
			assert.EqualError(t, err, "unknown visibility")
		})

		t.Run("should return error for non existing file", func(t *testing.T) {
			vis, err := adapter.Visibility(context.Background(), "nope.txt")
			assert.Empty(t, vis)
			pathErr := new(fs.PathError)
			assert.ErrorAs(t, err, &pathErr)
			assert.Equal(t, "stat", pathErr.Op)
			assert.Equal(t, unix.ENOENT, pathErr.Err)
		})

		t.Run("should return error for file outside base path", func(t *testing.T) {
			vis, err := adapter.Visibility(context.Background(), filepath.Join("..", "outside.txt"))
			assert.Empty(t, vis)
			assert.EqualError(t, err, "path should be relative to adapter base path")
		})
	})

	t.Run("SetVisibility", func(t *testing.T) {
		tempDir := t.TempDir()
		adapter, _ := adapters.NewLocalAdapter(tempDir, nil)

		t.Run("should not return error for existing file or folder", func(t *testing.T) {
			_ = adapter.Write(context.Background(), "vis/vis.txt", []byte("hello"), nil)

			err := adapter.SetVisibility(context.Background(), "vis/vis.txt", adapters.VisibilityPublic)
			assert.Empty(t, err)
			vis, _ := adapter.Visibility(context.Background(), "vis/vis.txt")
			assert.Equal(t, adapters.VisibilityPublic, vis)

			err = adapter.SetVisibility(context.Background(), "vis", adapters.VisibilityPublic)
			assert.Empty(t, err)
			vis, _ = adapter.Visibility(context.Background(), "vis")
			assert.Equal(t, adapters.VisibilityPublic, vis)
		})

		t.Run("should return error for nonexisting file", func(t *testing.T) {
			err := adapter.SetVisibility(context.Background(), "nonexisting.txt", adapters.VisibilityPrivate)
			pathErr := new(fs.PathError)
			assert.ErrorAs(t, err, &pathErr)
			assert.Equal(t, "stat", pathErr.Op)
			assert.Equal(t, unix.ENOENT, pathErr.Err)
		})

		t.Run("should return error for file outside base path", func(t *testing.T) {
			err := adapter.SetVisibility(context.Background(), filepath.Join("..", "outside.txt"), adapters.VisibilityPrivate)
			assert.EqualError(t, err, "path should be relative to adapter base path")
		})

		t.Run("should return error when visibility mode is invalid", func(t *testing.T) {
			err := adapter.SetVisibility(context.Background(), randomKey(), adapters.VisibilityMode(randomKey()))
			assert.ErrorIs(t, err, adapters.ErrInvalidVisibilityMode)
		})
	})
}
