package adapters_test

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"gitlab.com/tbhaxor/gofsx/adapters"
)

func getTempDir(t *testing.T) string {
	tempDir := filepath.Join(os.TempDir(), fmt.Sprintf("gofsx-test-%d", rand.Int()))
	err := os.MkdirAll(tempDir, 0o755)
	assert.Nil(t, err)
	t.Cleanup(func() { os.RemoveAll(tempDir) })
	return tempDir
}

func TestLocalAdapter(t *testing.T) {
	t.Run("NewLocalAdapter", func(t *testing.T) {
		t.Run("should return error when path doesn't exist", func(t *testing.T) {
			nonExistingDir := filepath.Join(os.TempDir(), fmt.Sprintf("%d", rand.Int()), "non-existing")

			localAdapter, err := adapters.NewLocalAdapter(nonExistingDir, nil)
			assert.NotNil(t, err)
			assert.Nil(t, localAdapter)
		})

		t.Run("should make return error when base is not a directory", func(t *testing.T) {
			filePathAsBase := filepath.Join(os.TempDir(), fmt.Sprintf("%d", rand.Int()))
			t.Cleanup(func() { os.Remove(filePathAsBase) })
			assert.Nil(t, os.WriteFile(filePathAsBase, []byte{}, 0o644))

			localAdapter, err := adapters.NewLocalAdapter("/home/tbhaxor", nil)
			assert.NotNil(t, err)
			assert.Nil(t, localAdapter)
		})

		t.Run("should succeed with valid directory (absolute and relative)", func(t *testing.T) {
			tempDir := getTempDir(t)

			adapterAbs, errAbs := adapters.NewLocalAdapter(tempDir, nil)
			assert.Nil(t, errAbs)
			assert.NotNil(t, adapterAbs)

			relPath, _ := filepath.Rel(".", tempDir)
			adapterRel, errRel := adapters.NewLocalAdapter(relPath, nil)
			assert.Nil(t, errRel)
			assert.NotNil(t, adapterRel)
		})

		t.Run("should use custom visibility map if provided", func(t *testing.T) {
			tempDir := getTempDir(t)

			// TODO: Use tags to check the saved values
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
			assert.Nil(t, err)
			assert.NotNil(t, adapter)
		})
	})

	t.Run("PublicUrl", func(t *testing.T) {
		tempDir := getTempDir(t)

		t.Run("should return error as not supported", func(t *testing.T) {
			adapter, err := adapters.NewLocalAdapter(tempDir, nil)
			assert.NotNil(t, adapter)
			assert.Nil(t, err)

			_, err = adapter.GetPublicUrl(context.Background(), "somepath.png", nil)
			assert.NotNil(t, err)
			assert.EqualError(t, err, "operation not supported")
		})
	})

	t.Run("GetTemporaryUrl", func(t *testing.T) {
		tempDir := getTempDir(t)
		adapter, err := adapters.NewLocalAdapter(tempDir, nil)
		assert.Nil(t, err)
		assert.NotNil(t, adapter)

		t.Run("should return a temp file path with provided name", func(t *testing.T) {
			name := "myfile.tmp"
			path, err := adapter.GetTemporaryUrl(context.Background(), name, nil)
			assert.Nil(t, err)
			assert.Contains(t, path, name)
			assert.Contains(t, path, os.TempDir())
		})

		t.Run("should return a temp file path with random name if empty", func(t *testing.T) {
			path, err := adapter.GetTemporaryUrl(context.Background(), "", nil)
			assert.Nil(t, err)
			assert.Contains(t, path, os.TempDir())
			assert.NotEmpty(t, filepath.Base(path))
			assert.GreaterOrEqual(t, len(filepath.Base(path)), 5)
		})
	})

	t.Run("ListContents", func(t *testing.T) {
		tempDir := getTempDir(t)
		adapter, err := adapters.NewLocalAdapter(tempDir, nil)
		assert.Nil(t, err)
		assert.NotNil(t, adapter)

		t.Run("should list files in flat directory", func(t *testing.T) {
			files := []string{"a.txt", "b.txt", "c.txt"}
			for _, f := range files {
				assert.Nil(t, adapter.Write(context.Background(), f, []byte(f), nil))
			}

			contents, err := adapter.ListContents(context.Background(), "", false)
			assert.Nil(t, err)
			for _, f := range files {
				found := false
				for _, c := range contents {
					if strings.HasSuffix(c, f) {
						found = true
						break
					}
				}
				assert.True(t, found)
			}
		})

		t.Run("should list files recursively in nested directories", func(t *testing.T) {
			files := []string{
				"root.txt",
				"sub1/a.txt",
				"sub1/sub2/b.txt",
			}
			for _, f := range files {
				assert.Nil(t, adapter.Write(context.Background(), f, []byte(f), nil))
			}

			contents, err := adapter.ListContents(context.Background(), "", true)
			assert.Nil(t, err)
			for _, f := range files {
				found := false
				for _, c := range contents {
					if strings.HasSuffix(c, f) {
						found = true
						break
					}
				}
				assert.True(t, found, f+" not found in recursive contents")
			}
		})

		t.Run("should return empty for empty directory", func(t *testing.T) {
			emptyDir := filepath.Join(tempDir, "empty")
			assert.Nil(t, os.MkdirAll(emptyDir, 0o755))
			rel, _ := filepath.Rel(tempDir, emptyDir)

			contents, err := adapter.ListContents(context.Background(), rel, false)
			assert.Nil(t, err)
			assert.Empty(t, contents)
		})

		t.Run("should error for non-existent directory", func(t *testing.T) {
			_, err := adapter.ListContents(context.Background(), "nope", false)
			assert.NotNil(t, err)
		})

		t.Run("should error for file path", func(t *testing.T) {
			filename := "file.txt"
			assert.Nil(t, os.WriteFile(filepath.Join(tempDir, filename), []byte("file"), 0o644))

			_, err := adapter.ListContents(context.Background(), filename, false)
			assert.NotNil(t, err)
		})

		t.Run("should list only files, not directories, in flat mode", func(t *testing.T) {
			assert.Nil(t, os.MkdirAll(filepath.Join(tempDir, "dir1"), 0o755))
			assert.Nil(t, os.WriteFile(filepath.Join(tempDir, "dir1", "file1.txt"), []byte("f1"), 0o644))
			assert.Nil(t, os.WriteFile(filepath.Join(tempDir, "file2.txt"), []byte("f2"), 0o644))

			contents, err := adapter.ListContents(context.Background(), ".", false)
			assert.Nil(t, err)
			for _, c := range contents {
				info, err := os.Stat(c)
				assert.Nil(t, err)
				assert.False(t, info.IsDir())
			}
		})
	})

	t.Run("Write", func(t *testing.T) {
		tempDir := getTempDir(t)
		adapter, err := adapters.NewLocalAdapter(tempDir, nil)
		assert.Nil(t, err)
		assert.NotNil(t, adapter)

		t.Run("should write to a valid file", func(t *testing.T) {
			filename := "writefile.txt"
			content := []byte("write test")

			err := adapter.Write(context.Background(), filename, content, nil)
			assert.Nil(t, err)
			readContent, err := os.ReadFile(filepath.Join(tempDir, filename))
			assert.Nil(t, err)
			assert.Equal(t, content, readContent)
		})

		t.Run("should fail writing outside base path", func(t *testing.T) {
			err := adapter.Write(context.Background(), filepath.Join("..", "writefile.txt"), []byte("bad"), nil)
			assert.NotNil(t, err)
		})

		t.Run("should write to non-existent subdir", func(t *testing.T) {
			err := adapter.Write(context.Background(), "subdir/notfound/file.txt", []byte("fail"), nil)
			assert.Nil(t, err)
		})

		t.Run("should fail with invalid options", func(t *testing.T) {
			filename := "invalidopt.txt"
			options := &adapters.LocalWriteOptions{OpenMode: 0, FileMode: 0}

			err := adapter.Write(context.Background(), filename, []byte("badopt"), options)
			assert.NotNil(t, err)
		})
	})

	t.Run("Read", func(t *testing.T) {
		tempDir := getTempDir(t)
		adapter, err := adapters.NewLocalAdapter(tempDir, nil)
		assert.Nil(t, err)
		assert.NotNil(t, adapter)

		t.Run("should read an existing file", func(t *testing.T) {
			filename := "readfile.txt"
			content := []byte("read test")
			assert.Nil(t, os.WriteFile(filepath.Join(tempDir, filename), content, 0o644))

			readContent, err := adapter.Read(context.Background(), filename)
			assert.Nil(t, err)
			assert.Equal(t, content, readContent)
		})

		t.Run("should fail reading non-existent file", func(t *testing.T) {
			_, err := adapter.Read(context.Background(), "doesnotexist.txt")
			assert.NotNil(t, err)
		})

		t.Run("should fail reading outside base path", func(t *testing.T) {
			_, err := adapter.Read(context.Background(), "../outside.txt")
			assert.NotNil(t, err)
		})
	})

	t.Run("Delete", func(t *testing.T) {
		tempDir := getTempDir(t)
		adapter, err := adapters.NewLocalAdapter(tempDir, nil)
		assert.Nil(t, err)
		assert.NotNil(t, adapter)

		t.Run("should delete an existing file", func(t *testing.T) {
			filename := "deletefile.txt"
			assert.Nil(t, os.WriteFile(filepath.Join(tempDir, filename), []byte("bye"), 0o644))

			err := adapter.Delete(context.Background(), filename, false)
			assert.Nil(t, err)
			_, err = os.Stat(filepath.Join(tempDir, filename))
			assert.True(t, os.IsNotExist(err))
		})

		t.Run("should not error deleting non-existent file", func(t *testing.T) {
			err := adapter.Delete(context.Background(), "doesnotexist.txt", false)
			assert.NotNil(t, err)
		})

		t.Run("should delete a directory recursively", func(t *testing.T) {
			dir := filepath.Join(tempDir, "subdir1/subdir2")
			assert.Nil(t, os.MkdirAll(dir, 0o755))
			file := filepath.Join(dir, "file.txt")
			assert.Nil(t, os.WriteFile(file, []byte("data"), 0o644))
			relDir, _ := filepath.Rel(tempDir, dir)

			err := adapter.Delete(context.Background(), relDir, true)
			assert.Nil(t, err)
			_, err = os.Stat(filepath.Join(tempDir, relDir))
			assert.True(t, os.IsNotExist(err))
		})

		t.Run("should error deleting a directory non-recursively if not empty", func(t *testing.T) {
			dir := filepath.Join(tempDir, "dirnonrec")
			assert.Nil(t, os.MkdirAll(dir, 0o755))
			file := filepath.Join(dir, "file.txt")
			assert.Nil(t, os.WriteFile(file, []byte("data"), 0o644))
			relDir, _ := filepath.Rel(tempDir, dir)

			err := adapter.Delete(context.Background(), relDir, false)
			assert.NotNil(t, err)
		})

		t.Run("should error deleting outside base path", func(t *testing.T) {
			err := adapter.Delete(context.Background(), "../outside.txt", false)
			assert.NotNil(t, err)
		})
	})

	t.Run("Move", func(t *testing.T) {
		tempDir := getTempDir(t)
		adapter, err := adapters.NewLocalAdapter(tempDir, nil)
		assert.Nil(t, err)
		assert.NotNil(t, adapter)

		t.Run("should move an existing file to a new file", func(t *testing.T) {
			src := "movefile.txt"
			dst := "movedfile.txt"
			content := []byte("move me")
			assert.Nil(t, os.WriteFile(filepath.Join(tempDir, src), content, 0o644))

			err := adapter.Move(context.Background(), src, dst)
			assert.Nil(t, err)
			_, err = os.Stat(filepath.Join(tempDir, src))
			assert.True(t, os.IsNotExist(err))
			moved, err := os.ReadFile(filepath.Join(tempDir, dst))
			assert.Nil(t, err)
			assert.Equal(t, content, moved)
		})

		t.Run("should move to a nested directory, creating it", func(t *testing.T) {
			src := "move2.txt"
			dst := "nested/dir/moved2.txt"
			content := []byte("deep move")
			assert.Nil(t, os.WriteFile(filepath.Join(tempDir, src), content, 0o644))

			err := adapter.Move(context.Background(), src, dst)
			assert.Nil(t, err)
			_, err = os.Stat(filepath.Join(tempDir, src))
			assert.True(t, os.IsNotExist(err))
			moved, err := os.ReadFile(filepath.Join(tempDir, dst))
			assert.Nil(t, err)
			assert.Equal(t, content, moved)
		})

		t.Run("should error moving non-existent source file", func(t *testing.T) {
			err := adapter.Move(context.Background(), "nope.txt", "dst3.txt")
			assert.NotNil(t, err)
		})

		t.Run("should error moving to destination outside base path", func(t *testing.T) {
			src := "src3.txt"
			assert.Nil(t, os.WriteFile(filepath.Join(tempDir, src), []byte("bad dst"), 0o644))
			err := adapter.Move(context.Background(), src, "../outside.txt")
			assert.NotNil(t, err)
		})

		t.Run("should error moving from source outside base path", func(t *testing.T) {
			err := adapter.Move(context.Background(), "../outside.txt", "dst4.txt")
			assert.NotNil(t, err)
		})

		t.Run("should move to self (no-op or error)", func(t *testing.T) {
			src := "selfmove.txt"
			assert.Nil(t, os.WriteFile(filepath.Join(tempDir, src), []byte("self"), 0o644))
			err := adapter.Move(context.Background(), src, src)
			// os.Rename may succeed or error, so just check no panic and file exists
			assert.Nil(t, err)
			moved, err := os.ReadFile(filepath.Join(tempDir, src))
			assert.Nil(t, err)
			assert.Equal(t, []byte("self"), moved)
		})

		t.Run("should overwrite destination if exists", func(t *testing.T) {
			src := "src4.txt"
			dst := "dst4.txt"
			assert.Nil(t, os.WriteFile(filepath.Join(tempDir, src), []byte("src"), 0o644))
			assert.Nil(t, os.WriteFile(filepath.Join(tempDir, dst), []byte("dst"), 0o644))
			err := adapter.Move(context.Background(), src, dst)
			assert.Nil(t, err)
			_, err = os.Stat(filepath.Join(tempDir, src))
			assert.True(t, os.IsNotExist(err))
			moved, err := os.ReadFile(filepath.Join(tempDir, dst))
			assert.Nil(t, err)
			assert.Equal(t, []byte("src"), moved)
		})

		t.Run("should move a directory", func(t *testing.T) {
			srcDir := filepath.Join(tempDir, "dirmove")
			dstDir := filepath.Join(tempDir, "dirmoved")
			assert.Nil(t, os.MkdirAll(srcDir, 0o755))
			file := filepath.Join(srcDir, "file.txt")
			assert.Nil(t, os.WriteFile(file, []byte("dirdata"), 0o644))
			relSrc, _ := filepath.Rel(tempDir, srcDir)
			relDst, _ := filepath.Rel(tempDir, dstDir)
			err := adapter.Move(context.Background(), relSrc, relDst)
			assert.Nil(t, err)
			_, err = os.Stat(srcDir)
			assert.True(t, os.IsNotExist(err))
			moved, err := os.ReadFile(filepath.Join(dstDir, "file.txt"))
			assert.Nil(t, err)
			assert.Equal(t, []byte("dirdata"), moved)
		})

		t.Run("should move a symlink (not target)", func(t *testing.T) {
			target := filepath.Join(tempDir, "target.txt")
			symlink := filepath.Join(tempDir, "symlink.txt")
			assert.Nil(t, os.WriteFile(target, []byte("symlinkdata"), 0o644))
			assert.Nil(t, os.Symlink(target, symlink))
			relSrc, _ := filepath.Rel(tempDir, symlink)
			relDst := "symlinkmoved.txt"
			err := adapter.Move(context.Background(), relSrc, relDst)
			assert.Nil(t, err)
			_, err = os.Lstat(filepath.Join(tempDir, relSrc))
			assert.True(t, os.IsNotExist(err))
			// The moved file should still be a symlink
			info, err := os.Lstat(filepath.Join(tempDir, relDst))
			assert.Nil(t, err)
			assert.True(t, info.Mode()&os.ModeSymlink != 0)
		})
	})

	t.Run("Copy", func(t *testing.T) {
		tempDir := getTempDir(t)
		adapter, err := adapters.NewLocalAdapter(tempDir, nil)
		assert.Nil(t, err)
		assert.NotNil(t, adapter)

		t.Run("should copy an existing file to a new file", func(t *testing.T) {
			src := "srcfile.txt"
			dst := "dstfile.txt"
			content := []byte("copy me")
			assert.Nil(t, os.WriteFile(filepath.Join(tempDir, src), content, 0o644))

			err := adapter.Copy(context.Background(), src, dst)
			assert.Nil(t, err)
			copied, err := os.ReadFile(filepath.Join(tempDir, dst))
			assert.Nil(t, err)
			assert.Equal(t, content, copied)
		})

		t.Run("should copy to a nested directory, creating it", func(t *testing.T) {
			src := "src2.txt"
			dst := "nested/dir/dst2.txt"
			content := []byte("deep copy")
			assert.Nil(t, os.WriteFile(filepath.Join(tempDir, src), content, 0o644))

			err := adapter.Copy(context.Background(), src, dst)
			assert.Nil(t, err)
			copied, err := os.ReadFile(filepath.Join(tempDir, dst))
			assert.Nil(t, err)
			assert.Equal(t, content, copied)
		})

		t.Run("should error copying non-existent source file", func(t *testing.T) {
			err := adapter.Copy(context.Background(), "nope.txt", "dst3.txt")
			assert.NotNil(t, err)
		})

		t.Run("should error copying to destination outside base path", func(t *testing.T) {
			src := "src3.txt"
			assert.Nil(t, os.WriteFile(filepath.Join(tempDir, src), []byte("bad dst"), 0o644))
			err := adapter.Copy(context.Background(), src, "../outside.txt")
			assert.NotNil(t, err)
		})

		t.Run("should error copying from source outside base path", func(t *testing.T) {
			err := adapter.Copy(context.Background(), "../outside.txt", "dst4.txt")
			assert.NotNil(t, err)
		})

		t.Run("should error copying to the same file", func(t *testing.T) {
			src := "samefile.txt"
			assert.Nil(t, os.WriteFile(filepath.Join(tempDir, src), []byte("same"), 0o644))
			err := adapter.Copy(context.Background(), src, src)
			assert.NotNil(t, err)
			assert.Contains(t, err.Error(), "copying to save file is not allowed")
		})
	})

	t.Run("Exists", func(t *testing.T) {
		tempDir := getTempDir(t)
		adapter, err := adapters.NewLocalAdapter(tempDir, nil)
		assert.Nil(t, err)
		assert.NotNil(t, adapter)

		t.Run("should return true for existing file", func(t *testing.T) {
			filename := "exists.txt"
			assert.Nil(t, os.WriteFile(filepath.Join(tempDir, filename), []byte("exists"), 0o644))

			exists, err := adapter.Exists(context.Background(), filename)
			assert.Nil(t, err)
			assert.True(t, exists)
		})

		t.Run("should return false for non-existent file", func(t *testing.T) {
			exists, err := adapter.Exists(context.Background(), "nope.txt")
			assert.Nil(t, err)
			assert.False(t, exists)
		})

		t.Run("should error for outside base path", func(t *testing.T) {
			_, err := adapter.Exists(context.Background(), "../outside.txt")
			assert.NotNil(t, err)
		})
	})

	t.Run("LastModified", func(t *testing.T) {
		tempDir := getTempDir(t)
		adapter, err := adapters.NewLocalAdapter(tempDir, nil)
		assert.Nil(t, err)
		assert.NotNil(t, adapter)

		t.Run("should return mod time for existing file", func(t *testing.T) {
			filename := "modappend.txt"
			assert.Nil(t, os.WriteFile(filepath.Join(tempDir, filename), []byte("first"), 0o644))
			ts1, err := adapter.LastModified(context.Background(), filename)
			assert.Nil(t, err)
			assert.NotNil(t, ts1)

			// Wait a bit to ensure mod time changes
			time.Sleep(2 * time.Second)
			f, err := os.OpenFile(filepath.Join(tempDir, filename), os.O_APPEND|os.O_WRONLY, 0o644)
			assert.Nil(t, err)
			_, err = f.Write([]byte("second"))
			assert.Nil(t, err)
			assert.Nil(t, f.Close())

			ts2, err := adapter.LastModified(context.Background(), filename)
			assert.Nil(t, err)
			assert.NotNil(t, ts2)
			assert.True(t, ts2.After(*ts1))
		})

		t.Run("should error for non-existent file", func(t *testing.T) {
			_, err := adapter.LastModified(context.Background(), "nope.txt")
			assert.NotNil(t, err)
		})
	})

	t.Run("Size", func(t *testing.T) {
		tempDir := getTempDir(t)
		adapter, err := adapters.NewLocalAdapter(tempDir, nil)
		assert.Nil(t, err)
		assert.NotNil(t, adapter)

		t.Run("should return size for existing file", func(t *testing.T) {
			filename := "size.txt"
			content := []byte("12345")
			assert.Nil(t, os.WriteFile(filepath.Join(tempDir, filename), content, 0o644))

			size, err := adapter.Size(context.Background(), filename)
			assert.Nil(t, err)
			assert.Equal(t, uint(len(content)), size)
		})

		t.Run("should error for non-existent file", func(t *testing.T) {
			_, err := adapter.Size(context.Background(), "nope.txt")
			assert.NotNil(t, err)
		})
	})

	t.Run("MimeType", func(t *testing.T) {
		tempDir := getTempDir(t)
		adapter, err := adapters.NewLocalAdapter(tempDir, nil)
		assert.Nil(t, err)
		assert.NotNil(t, adapter)

		t.Run("should return mime for existing file", func(t *testing.T) {
			filename := "mime.txt"
			assert.Nil(t, os.WriteFile(filepath.Join(tempDir, filename), []byte("plain text"), 0o644))

			mime, err := adapter.MimeType(context.Background(), filename)
			assert.Nil(t, err)
			assert.NotNil(t, mime)
			assert.True(t, strings.HasPrefix(mime, "text/plain"))
		})

		t.Run("should error for non-existent file", func(t *testing.T) {
			_, err := adapter.MimeType(context.Background(), "nope.txt")
			assert.NotNil(t, err)
		})
	})

	t.Run("ComputeChecksum", func(t *testing.T) {
		tempDir := getTempDir(t)
		adapter, err := adapters.NewLocalAdapter(tempDir, nil)
		assert.Nil(t, err)
		assert.NotNil(t, adapter)

		t.Run("should return checksum for existing file", func(t *testing.T) {
			content := []byte("checksum")
			hash := sha1.New()
			hash.Write(content)
			digest := hex.EncodeToString(hash.Sum(nil))
			hash.Reset()
			filename := "sum.txt"
			os.WriteFile(filepath.Join(tempDir, filename), content, 0o644)

			cs, err := adapter.ComputeChecksum(context.Background(), filename, hash)
			assert.Nil(t, err)
			assert.Equal(t, digest, cs)
			assert.NotEmpty(t, cs)
		})

		t.Run("should error for non-existent file", func(t *testing.T) {
			_, err := adapter.ComputeChecksum(context.Background(), "nope.txt", sha1.New())
			assert.NotNil(t, err)
		})
	})

	t.Run("Visibility", func(t *testing.T) {
		tempDir := getTempDir(t)
		adapter, err := adapters.NewLocalAdapter(tempDir, nil)
		assert.Nil(t, err)
		assert.NotNil(t, adapter)

		t.Run("should get for existing file", func(t *testing.T) {
			filename := fmt.Sprintf("vis-%d.txt", rand.Int())
			assert.Nil(t, os.WriteFile(filepath.Join(tempDir, filename), []byte("vis"), 0o644))

			vis, err := adapter.Visibility(context.Background(), filename)
			assert.Nil(t, err)
			assert.Equal(t, adapters.VisibilityPublic, vis)

			assert.Nil(t, adapter.SetVisibility(context.Background(), filename, adapters.VisibilityPrivate))
			vis, err = adapter.Visibility(context.Background(), filename)
			assert.Nil(t, err)
			assert.Equal(t, adapters.VisibilityPrivate, vis)
		})

		t.Run("should error if file perm does not match with constructor", func(t *testing.T) {
			filename := fmt.Sprintf("vis-%d.txt", rand.Int())
			assert.Nil(t, os.WriteFile(filepath.Join(tempDir, filename), []byte("vis"), 0o100))

			vis, err := adapter.Visibility(context.Background(), filename)
			fmt.Println("VIS tbhaxor", len(vis))
			assert.EqualError(t, err, "unknown visibility")
		})

		t.Run("should error for non-existent file", func(t *testing.T) {
			_, err := adapter.Visibility(context.Background(), "nope.txt")
			assert.NotNil(t, err)
		})

		t.Run("should fail writing outside base path", func(t *testing.T) {
			_, err := adapter.Visibility(context.Background(), filepath.Join("..", "outside.txt"))
			assert.NotNil(t, err)
		})

	})

	t.Run("SetVisibility", func(t *testing.T) {
		tempDir := getTempDir(t)
		adapter, err := adapters.NewLocalAdapter(tempDir, nil)
		assert.Nil(t, err)
		assert.NotNil(t, adapter)

		t.Run("should set for existing file", func(t *testing.T) {
			filename := "setvis.txt"
			assert.Nil(t, os.WriteFile(filepath.Join(tempDir, filename), []byte("setvis"), 0o644))
			err = adapter.SetVisibility(context.Background(), filename, adapters.VisibilityPrivate)
			assert.Nil(t, err)

			err = adapter.SetVisibility(context.Background(), "nope.txt", adapters.VisibilityPrivate)
			assert.NotNil(t, err)
		})

		t.Run("should error for nonexisting file", func(t *testing.T) {
			assert.NotNil(t, adapter.SetVisibility(context.Background(), "nonexisting.txt", adapters.VisibilityPrivate))
		})

		t.Run("should fail writing outside base path", func(t *testing.T) {
			assert.NotNil(t, adapter.SetVisibility(context.Background(), filepath.Join("..", "outside.txt"), adapters.VisibilityPrivate))
		})
	})
}
