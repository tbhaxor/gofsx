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
	"strings"
	"testing"
	"time"

	"github.com/jlaffaye/ftp"
	"github.com/stretchr/testify/assert"
	"gitlab.com/tbhaxor/gofsx/adapters"
)

func setupFileForFtpAdapter(t *testing.T, adapter adapters.FTPAdapter) string {
	path := randomKey() + ".txt"
	err := adapter.Write(context.Background(), path, []byte("hello world"), nil)
	assert.Empty(t, err)
	t.Cleanup(func() {
		_ = adapter.Delete(context.Background(), path, false)
	})
	return path
}

func TestFTPAdapter(t *testing.T) {
	adapter, err := adapters.NewFTPAdapter(context.Background(), "ftp://gofsx:gofsx@localhost:21/tmp-dir")
	if err != nil {
		t.Error(err)
		t.FailNow()
		return
	}

	t.Run("should return error when context deadline exceeds", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 0)
		defer cancel()

		adapter, err := adapters.NewFTPAdapter(ctx, "ftp://test:test@localhost:2121/tmp-dir")
		assert.Empty(t, adapter)
		assert.ErrorIs(t, err, context.DeadlineExceeded)
	})

	t.Run("should return error when protocol is not ftp", func(t *testing.T) {
		adapter, err := adapters.NewFTPAdapter(context.Background(), "test://test:test@localhost:21/tmp-dir")
		assert.Empty(t, adapter)
		assert.NotEmpty(t, err)
	})

	t.Run("should return error when incorrect credentials are passed", func(t *testing.T) {
		adapter, err := adapters.NewFTPAdapter(context.Background(), fmt.Sprintf("ftp://%s:%s@localhost:21/tmp-dir", randomKey(), randomKey()))
		assert.Empty(t, adapter)
		assert.NotEmpty(t, err)
	})

	t.Run("should return ftp adapter with valid parameters", func(t *testing.T) {
		adapter, err := adapters.NewFTPAdapter(context.Background(), "ftp://gofsx:gofsx@localhost:21/tmp-dir")
		t.Cleanup(func() {
			_ = adapter.GetClient().Quit()
		})
		assert.Empty(t, err)
		assert.NotEmpty(t, adapter)
	})

	t.Run("Visibility", func(t *testing.T) {
		t.Run("should return error", func(t *testing.T) {
			vis, err := adapter.Visibility(context.Background(), randomKey())
			assert.Empty(t, vis)
			assert.ErrorIs(t, err, errors.ErrUnsupported)
		})
	})

	t.Run("SetVisibility", func(t *testing.T) {
		t.Run("should return error", func(t *testing.T) {
			vis, err := adapter.Visibility(context.Background(), randomKey())
			assert.Empty(t, vis)
			assert.ErrorIs(t, err, errors.ErrUnsupported)
		})
	})

	t.Run("WriteStream", func(t *testing.T) {
		t.Run("should return error when context deadline exceeds", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
			defer cancel()

			assert.ErrorIs(t, context.DeadlineExceeded, adapter.WriteStream(ctx, randomKey(), strings.NewReader("hello world"), nil))
		})

		t.Run("should create file if does not exist", func(t *testing.T) {
			path := randomKey()
			t.Cleanup(func() {
				_ = adapter.Delete(context.Background(), path, false)
			})

			exists, _ := adapter.Exists(context.Background(), path)
			assert.False(t, exists)
			assert.Empty(t, adapter.WriteStream(context.Background(), path, strings.NewReader("hello world"), nil))
			exists, _ = adapter.Exists(context.Background(), path)
			assert.True(t, exists)
		})

		t.Run("should overwrite to existing file", func(t *testing.T) {
			path := setupFileForFtpAdapter(t, adapter)

			assert.Empty(t, adapter.WriteStream(context.Background(), path, strings.NewReader("new contents"), nil))
			content, _ := adapter.Read(context.Background(), path)
			assert.Equal(t, []byte("new contents"), content)
		})

		t.Run("should append to file iff configured", func(t *testing.T) {
			path := setupFileForFtpAdapter(t, adapter)
			assert.Empty(t, adapter.WriteStream(context.Background(), path, strings.NewReader("new contents"), &adapters.FTPWriteConfig{Append: true}))
			content, _ := adapter.Read(context.Background(), path)
			assert.Equal(t, []byte("hello worldnew contents"), content)
		})

		t.Run("should create parent directories automatically", func(t *testing.T) {
			baseDir := randomKey()
			path := baseDir + "/" + randomKey() + "/" + randomKey() + ".txt"
			t.Cleanup(func() {
				_ = adapter.Delete(context.Background(), baseDir, true)
			})

			assert.Empty(t, adapter.WriteStream(context.Background(), path, strings.NewReader("hello world"), nil))
			exists, err := adapter.Exists(context.Background(), path)
			assert.Empty(t, err)
			assert.True(t, exists)
		})

		t.Run("should return error when stream is nil", func(t *testing.T) {
			assert.ErrorIs(t, adapter.WriteStream(context.Background(), randomKey(), nil, nil), adapters.ErrNilReader)
		})
	})

	t.Run("ReadStream", func(t *testing.T) {
		t.Run("should return error if file does not exist", func(t *testing.T) {
			reader, err := adapter.ReadStream(context.Background(), randomKey())
			assert.Empty(t, reader)
			assert.NotEmpty(t, err)
		})

		t.Run("should return error when context deadline exceeds", func(t *testing.T) {
			path := setupFileForFtpAdapter(t, adapter)
			ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
			defer cancel()

			reader, err := adapter.ReadStream(ctx, path)
			assert.Empty(t, reader)
			assert.ErrorIs(t, context.DeadlineExceeded, err)
		})

		t.Run("should return contents of existing file", func(t *testing.T) {
			path := setupFileForFtpAdapter(t, adapter)

			reader, err := adapter.ReadStream(context.Background(), path)
			assert.Empty(t, err)
			defer func(reader io.ReadCloser) {
				_ = reader.Close()
			}(reader)
			content, err := io.ReadAll(reader)
			assert.Empty(t, err)
			assert.Equal(t, []byte("hello world"), content)
		})
	})

	t.Run("Write", func(t *testing.T) {
		t.Run("should return error when context deadline exceeds", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
			defer cancel()

			assert.ErrorIs(t, context.DeadlineExceeded, adapter.Write(ctx, randomKey(), nil, nil))
		})

		t.Run("should create file if does not exist", func(t *testing.T) {
			path := randomKey()
			t.Cleanup(func() {
				_ = adapter.Delete(context.Background(), path, false)
			})
			existsBeforeWrite, _ := adapter.Exists(context.Background(), path)
			assert.False(t, existsBeforeWrite)

			assert.Empty(t, adapter.Write(context.Background(), path, []byte("hello world"), nil))

			existsAfterWrite, _ := adapter.Exists(context.Background(), path)
			assert.True(t, existsAfterWrite)
		})

		t.Run("should overwrite to existing file", func(t *testing.T) {
			path := setupFileForFtpAdapter(t, adapter)

			assert.Empty(t, adapter.Write(context.Background(), path, []byte("new contents"), nil))
			content, _ := adapter.Read(context.Background(), path)
			assert.Equal(t, []byte("new contents"), content)
		})

		t.Run("should append to file iff configured", func(t *testing.T) {
			path := setupFileForFtpAdapter(t, adapter)
			assert.Empty(t, adapter.Write(context.Background(), path, []byte("new contents"), &adapters.FTPWriteConfig{Append: true}))
			content, _ := adapter.Read(context.Background(), path)
			assert.Equal(t, []byte("hello worldnew contents"), content)
		})

		t.Run("should create parent directories automatically", func(t *testing.T) {
			baseDir := randomKey()
			path := baseDir + "/" + randomKey() + "/" + randomKey() + ".txt"
			t.Cleanup(func() {
				_ = adapter.Delete(context.Background(), baseDir, true)
			})

			assert.Empty(t, adapter.Write(context.Background(), path, nil, nil))
			exists, err := adapter.Exists(context.Background(), path)
			assert.Empty(t, err)
			assert.True(t, exists)
		})
	})

	t.Run("Read", func(t *testing.T) {
		t.Run("should return error if file does not exist", func(t *testing.T) {
			content, err := adapter.Read(context.Background(), randomKey())
			assert.Empty(t, content)
			assert.NotEmpty(t, err)
		})

		t.Run("should return error when context deadline exceeds", func(t *testing.T) {
			path := setupFileForFtpAdapter(t, adapter)
			ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
			defer cancel()

			content, err := adapter.Read(ctx, path)
			assert.Empty(t, content)
			assert.ErrorIs(t, context.DeadlineExceeded, err)
		})

		t.Run("should return contents of existing file", func(t *testing.T) {
			path := setupFileForFtpAdapter(t, adapter)

			content, err := adapter.Read(context.Background(), path)
			assert.Empty(t, err)
			assert.Equal(t, []byte("hello world"), content)
		})
	})

	t.Run("Size", func(t *testing.T) {
		t.Run("should return error when context deadline exceeds", func(t *testing.T) {
			path := setupFileForFtpAdapter(t, adapter)
			ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
			defer cancel()

			size, err := adapter.Size(ctx, path)
			assert.Zero(t, size)
			assert.ErrorIs(t, context.DeadlineExceeded, err)
		})

		t.Run("should return error if file does not exist", func(t *testing.T) {
			size, err := adapter.Size(context.Background(), randomKey())
			assert.Zero(t, size)
			assert.NotEmpty(t, err)
		})

		t.Run("should return size of the existing file", func(t *testing.T) {
			path := setupFileForFtpAdapter(t, adapter)

			size, err := adapter.Size(context.Background(), path)
			assert.Equal(t, uint(11), size)
			assert.Empty(t, err)
		})
	})

	t.Run("Move", func(t *testing.T) {
		t.Run("should return error when context deadline exceeds", func(t *testing.T) {
			path := setupFileForFtpAdapter(t, adapter)
			ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
			defer cancel()

			assert.ErrorIs(t, context.DeadlineExceeded, adapter.Move(ctx, path, path+".new"))
		})

		t.Run("should return error if file does not exist", func(t *testing.T) {
			assert.NotEmpty(t, adapter.Move(context.Background(), randomKey(), randomKey()))
		})

		t.Run("should rename the source file", func(t *testing.T) {
			path := setupFileForFtpAdapter(t, adapter)
			newName := randomKey()
			t.Cleanup(func() {
				_ = adapter.Delete(context.Background(), newName, false)
			})

			exists, _ := adapter.Exists(context.Background(), path)
			assert.True(t, exists)
			exists, _ = adapter.Exists(context.Background(), newName)
			assert.False(t, exists)

			assert.Empty(t, adapter.Move(context.Background(), path, newName))

			exists, _ = adapter.Exists(context.Background(), path)
			assert.False(t, exists)
			exists, _ = adapter.Exists(context.Background(), newName)
			assert.True(t, exists)
		})

		t.Run("should create parent directories if dest path is deeply nested", func(t *testing.T) {
			path := setupFileForFtpAdapter(t, adapter)
			baseDir := randomKey()
			newName := baseDir + "/" + randomKey() + "/" + randomKey()
			t.Cleanup(func() {
				_ = adapter.Delete(context.Background(), newName, true)
			})

			exists, _ := adapter.Exists(context.Background(), path)
			assert.True(t, exists)
			exists, _ = adapter.Exists(context.Background(), newName)
			assert.False(t, exists)

			assert.Empty(t, adapter.Move(context.Background(), path, newName))

			exists, _ = adapter.Exists(context.Background(), path)
			assert.False(t, exists)
			exists, _ = adapter.Exists(context.Background(), newName)
			assert.True(t, exists)
		})
	})

	t.Run("MimeType", func(t *testing.T) {
		t.Run("should return error when context deadline exceeds", func(t *testing.T) {
			path := setupFileForFtpAdapter(t, adapter)
			ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
			defer cancel()

			mimeType, err := adapter.MimeType(ctx, path)
			assert.Empty(t, mimeType)
			assert.ErrorIs(t, context.DeadlineExceeded, err)
		})

		t.Run("should return error if file does not exist", func(t *testing.T) {
			mimeType, err := adapter.MimeType(context.Background(), randomKey())
			assert.Empty(t, mimeType)
			assert.NotEmpty(t, err)
		})

		// TODO: Implement this when you have a test case for nil mime type
		t.Run("should return empty string when mime type can not be detected", func(t *testing.T) {
			path := randomKey()
			t.Cleanup(func() {
				_ = adapter.Delete(context.Background(), path, false)
			})

			_ = adapter.Write(context.Background(), path, []byte{0, 0, 0}, nil)
			fmt.Println(adapter.MimeType(context.Background(), path))
		})

		t.Run("should return mime type of existing file", func(t *testing.T) {
			path := setupFileForFtpAdapter(t, adapter)

			mimeType, err := adapter.MimeType(context.Background(), path)
			assert.Regexp(t, `^text/plain`, mimeType)
			assert.Empty(t, err)
		})
	})

	t.Run("ListContents", func(t *testing.T) {
		baseDir := randomKey()
		paths := []string{
			randomKey(),
			randomKey(),
			baseDir + "/" + randomKey(),
			baseDir + "/" + randomKey(),
			baseDir + "/" + randomKey() + "/" + randomKey(),
		}
		for _, path := range paths {
			err := adapter.Write(context.Background(), path, []byte("hello world"), nil)
			assert.Empty(t, err)
		}
		t.Cleanup(func() {
			_ = adapter.Delete(context.Background(), baseDir, true)
			for _, path := range paths {
				if !strings.HasPrefix(path, baseDir+"/") {
					_ = adapter.Delete(context.Background(), path, false)
				}
			}
		})

		t.Run("should return error when context deadline exceeds", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
			defer cancel()

			files, err := adapter.ListContents(ctx, ".", false)
			assert.Len(t, files, 0)
			assert.ErrorIs(t, context.DeadlineExceeded, err)
		})

		t.Run("should return first level of nesting if recurse is unset", func(t *testing.T) {
			files, err := adapter.ListContents(context.Background(), "", false)
			assert.Empty(t, err)
			assert.GreaterOrEqual(t, len(files), 3)
			assert.Contains(t, files, baseDir)
			assert.Contains(t, files, paths[0])
			assert.Contains(t, files, paths[1])
		})

		t.Run("should take path as prefix directory", func(t *testing.T) {
			files, err := adapter.ListContents(context.Background(), baseDir, true)
			assert.Empty(t, err)
			assert.Len(t, files, 3)
			for _, path := range paths {
				if strings.HasPrefix(path, baseDir+"/") {
					assert.Contains(t, files, path)
				}
			}

		})

		t.Run("should return nested level if recurse is set", func(t *testing.T) {
			files, err := adapter.ListContents(context.Background(), "", true)
			assert.Empty(t, err)
			assert.GreaterOrEqual(t, len(files), 4)
			for _, path := range paths {
				assert.Contains(t, files, path)
			}
		})
	})

	t.Run("LastModified", func(t *testing.T) {
		t.Run("should return error when context deadline exceeds", func(t *testing.T) {
			path := setupFileForFtpAdapter(t, adapter)
			ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
			defer cancel()

			modTime, err := adapter.LastModified(ctx, path)
			assert.Empty(t, modTime)
			assert.ErrorIs(t, context.DeadlineExceeded, err)
		})

		t.Run("should return error if file does not exist", func(t *testing.T) {
			modTime, err := adapter.LastModified(context.Background(), randomKey())
			assert.Empty(t, modTime)
			assert.NotEmpty(t, err)
		})

		t.Run("should return modified time for existing file", func(t *testing.T) {
			path := setupFileForFtpAdapter(t, adapter)

			oldModTime, err := adapter.LastModified(context.Background(), path)
			assert.Empty(t, err)
			time.Sleep(3 * time.Second)
			_ = adapter.Write(context.Background(), path, []byte("something"), nil)
			newModTime, err := adapter.LastModified(context.Background(), path)
			assert.Empty(t, err)
			assert.True(t, oldModTime.Before(*newModTime))
		})
	})

	t.Run("GetTemporaryUrl", func(t *testing.T) {
		t.Run("should return unsupported error", func(t *testing.T) {
			publicUrl, httpHeaders, err := adapter.GetTemporaryUrl(context.Background(), randomKey(), nil)
			assert.Empty(t, publicUrl)
			assert.Empty(t, httpHeaders)
			assert.ErrorIs(t, errors.ErrUnsupported, err)
		})
	})

	t.Run("GetPublicUrl", func(t *testing.T) {
		t.Run("should return unsupported error", func(t *testing.T) {
			publicUrl, httpHeaders, err := adapter.GetPublicUrl(context.Background(), randomKey(), nil)
			assert.Empty(t, publicUrl)
			assert.Empty(t, httpHeaders)
			assert.ErrorIs(t, errors.ErrUnsupported, err)
		})
	})

	t.Run("GetClient", func(t *testing.T) {
		t.Run("should return ftp connection", func(t *testing.T) {
			var client any = adapter.GetClient()
			assert.NotEmpty(t, client)
			parsedClient, ok := client.(*ftp.ServerConn)
			assert.True(t, ok)
			_ = parsedClient.Quit()
		})
	})

	t.Run("Exists", func(t *testing.T) {
		t.Run("should return error when context deadline exceeds", func(t *testing.T) {
			path := setupFileForFtpAdapter(t, adapter)
			ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
			defer cancel()

			exists, err := adapter.Exists(ctx, path)
			assert.False(t, exists)
			assert.ErrorIs(t, context.DeadlineExceeded, err)
		})

		t.Run("should return true for existing file", func(t *testing.T) {
			path := setupFileForFtpAdapter(t, adapter)

			exists, err := adapter.Exists(context.Background(), path)
			assert.Empty(t, err)
			assert.True(t, exists)
		})

		t.Run("should return false for non existing file", func(t *testing.T) {
			exists, err := adapter.Exists(context.Background(), randomKey())
			assert.Empty(t, err)
			assert.False(t, exists)
		})
	})

	t.Run("Delete", func(t *testing.T) {
		t.Run("should return error when context deadline exceeds", func(t *testing.T) {
			path := setupFileForFtpAdapter(t, adapter)
			ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
			defer cancel()

			assert.ErrorIs(t, context.DeadlineExceeded, adapter.Delete(ctx, path, false))
		})

		t.Run("should return error for non existing file", func(t *testing.T) {
			assert.NotEmpty(t, adapter.Delete(context.Background(), randomKey(), false))
		})

		t.Run("should delete existing file", func(t *testing.T) {
			path := setupFileForFtpAdapter(t, adapter)

			exists, _ := adapter.Exists(context.Background(), path)
			assert.True(t, exists)
			assert.Empty(t, adapter.Delete(context.Background(), path, false))
			exists, _ = adapter.Exists(context.Background(), path)
			assert.False(t, exists)

		})

		t.Run("should delete existing directory iff recursive flag is set", func(t *testing.T) {
			baseDir := randomKey()
			paths := []string{
				baseDir + "/" + randomKey(),
				baseDir + "/" + randomKey(),
				baseDir + "/" + randomKey(),
				baseDir + "/" + randomKey(),
			}
			for _, path := range paths {
				_ = adapter.Write(context.Background(), path, []byte("hello world"), nil)
			}

			assert.Empty(t, adapter.Delete(context.Background(), baseDir, true))

			for _, path := range paths {
				exists, _ := adapter.Exists(context.Background(), path)
				assert.False(t, exists)
			}
			exists, _ := adapter.Exists(context.Background(), baseDir)
			assert.False(t, exists)
		})
	})

	t.Run("Copy", func(t *testing.T) {
		t.Run("should return error when context deadline exceeds", func(t *testing.T) {
			path := setupFileForFtpAdapter(t, adapter)
			ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
			defer cancel()

			assert.ErrorIs(t, context.DeadlineExceeded, adapter.Copy(ctx, path, randomKey()))
		})

		t.Run("should return error for non existing file", func(t *testing.T) {
			assert.NotEmpty(t, adapter.Copy(context.Background(), randomKey(), randomKey()))
		})

		t.Run("should copy the file keeping the old one", func(t *testing.T) {
			path := setupFileForFtpAdapter(t, adapter)
			newName := randomKey()
			t.Cleanup(func() {
				_ = adapter.Delete(context.Background(), newName, false)
			})

			exists, _ := adapter.Exists(context.Background(), path)
			assert.True(t, exists)
			exists, _ = adapter.Exists(context.Background(), newName)
			assert.False(t, exists)
			assert.Empty(t, adapter.Copy(context.Background(), path, newName))
			exists, _ = adapter.Exists(context.Background(), path)
			assert.True(t, exists)
			exists, _ = adapter.Exists(context.Background(), newName)
			assert.True(t, exists)
		})
	})

	t.Run("ComputeChecksum", func(t *testing.T) {
		t.Run("should return error when context deadline exceeds", func(t *testing.T) {
			path := setupFileForFtpAdapter(t, adapter)
			ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
			defer cancel()

			cs, err := adapter.ComputeChecksum(ctx, path, sha1.New())
			assert.Empty(t, cs)
			assert.ErrorIs(t, context.DeadlineExceeded, err)
		})

		t.Run("should return error if file does not exist", func(t *testing.T) {
			cs, err := adapter.ComputeChecksum(context.Background(), randomKey(), sha1.New())
			assert.Empty(t, cs)
			assert.NotEmpty(t, err)
		})

		t.Run("should return checksum digest for hasher", func(t *testing.T) {
			hashers := map[string]hash.Hash{
				"md5":    md5.New(),
				"sha1":   sha1.New(),
				"sha256": sha256.New(),
			}
			path := setupFileForFtpAdapter(t, adapter)

			for name, hasher := range hashers {
				_, err := hasher.Write([]byte("hello world"))
				if err != nil {
					t.Errorf("failed hasher write for %s", name)
					t.FailNow()
				}
				expectedDigest := hex.EncodeToString(hasher.Sum(nil))
				hasher.Reset()

				cs, err := adapter.ComputeChecksum(context.Background(), path, hasher)
				assert.Empty(t, err, "failed to get nil error for %s hasher", name)
				assert.Equal(t, expectedDigest, cs)
			}
		})

		t.Run("should use md5 if hasher is nil", func(t *testing.T) {
			h := md5.New()
			path := setupFileForFtpAdapter(t, adapter)

			_, err := h.Write([]byte("hello world"))
			assert.Empty(t, err)
			expectedDigest := hex.EncodeToString(h.Sum(nil))

			cs, err := adapter.ComputeChecksum(context.Background(), path, nil)
			assert.Empty(t, err)
			assert.Equal(t, expectedDigest, cs)
		})
	})
}
