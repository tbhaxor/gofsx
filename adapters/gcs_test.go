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
	"math/rand"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/storage"
	"github.com/aws/smithy-go/ptr"
	"github.com/stretchr/testify/assert"
	"gitlab.com/tbhaxor/gofsx/adapters"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/iterator"
)

func setupTestFileForGCSAdapter(t *testing.T, adapter adapters.GCSAdapter, config *adapters.GCSWriteConfig) string {
	key := randomKey()
	err := adapter.Write(context.Background(), key, []byte("hello world"), config)
	assert.Empty(t, err)
	t.Cleanup(func() {
		_ = adapter.Delete(context.Background(), key, false)
	})
	return key
}

func getTestGCSGenerations(client *storage.BucketHandle, key string) ([]string, error) {
	generations := make([]string, 0)
	it := client.Objects(context.Background(), &storage.Query{
		Prefix:   key,
		Versions: true,
	})

	for {
		attrs, err := it.Next()
		if errors.Is(err, iterator.Done) {
			return generations, nil
		} else if err != nil {
			return nil, err
		} else {
			generations = slices.Insert(generations, 0, strconv.FormatInt(attrs.Generation, 10))
		}
	}
}

func TestGCSAdapter(t *testing.T) {
	adapter, err := adapters.NewGCSAdapter(context.Background(), "gofsx-testing", nil)
	if err != nil {
		t.Error(err)
	}
	client := adapter.GetClient()

	t.Run("should return error when fetching application default credentials fails", func(t *testing.T) {
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
		adapter, err := adapters.NewGCSAdapter(context.Background(), "gofsx-testing", nil)
		assert.Empty(t, adapter)
		assert.NotEmpty(t, err)
	})

	t.Run("should return error when bucket does not exist", func(t *testing.T) {
		adapter, err := adapters.NewGCSAdapter(context.Background(), randomKey(), nil)
		assert.Empty(t, adapter)
		gErr := new(googleapi.Error)
		assert.ErrorAs(t, err, &gErr)
		assert.Equal(t, http.StatusBadRequest, gErr.Code)
	})

	t.Run("should use default acl when visibility map is nil", func(t *testing.T) {
		privateKey := setupTestFileForGCSAdapter(t, adapter, nil)
		publicKey := setupTestFileForGCSAdapter(t, adapter, &adapters.GCSWriteConfig{Visibility: adapters.VisibilityPublic})

		attrs, _ := client.Object(publicKey).Attrs(context.Background())
		assert.Len(t, attrs.ACL, 2)
		attrs, _ = client.Object(privateKey).Attrs(context.Background())
		assert.Len(t, attrs.ACL, 1)
	})

	t.Run("should use provided acl when visibility map is set", func(t *testing.T) {
		adapter, _ := adapters.NewGCSAdapter(context.Background(), "gofsx-testing", map[adapters.VisibilityMode]string{
			adapters.VisibilityPrivate: "publicRead",
			adapters.VisibilityPublic:  "private",
		})
		privateKey := setupTestFileForGCSAdapter(t, adapter, nil)
		publicKey := setupTestFileForGCSAdapter(t, adapter, &adapters.GCSWriteConfig{Visibility: adapters.VisibilityPublic})

		attrs, _ := client.Object(publicKey).Attrs(context.Background())
		assert.Len(t, attrs.ACL, 1)
		attrs, _ = client.Object(privateKey).Attrs(context.Background())
		assert.Len(t, attrs.ACL, 2)
	})

	t.Run("should return error when context deadline exceeds", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
		defer cancel()

		adapter, err := adapters.NewGCSAdapter(ctx, "gofsx-testing", nil)
		assert.Empty(t, adapter)
		assert.ErrorIs(t, context.DeadlineExceeded, err)
	})

	t.Run("Write", func(t *testing.T) {
		t.Run("should return error when context deadline exceeds", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
			defer cancel()

			assert.ErrorIs(t, adapter.Write(ctx, randomKey(), nil, nil), context.DeadlineExceeded)
		})

		t.Run("should create new object if it does not exist", func(t *testing.T) {
			key := randomKey()
			t.Cleanup(func() {
				_ = adapter.Delete(context.Background(), key, false)
			})

			exists, _ := adapter.Exists(context.Background(), key)
			assert.False(t, exists)
			assert.Empty(t, adapter.Write(context.Background(), key, []byte("hello world"), nil))
			exists, _ = adapter.Exists(context.Background(), key)
			assert.True(t, exists)
		})

		t.Run("should create new version if object exists", func(t *testing.T) {
			key := setupTestFileForGCSAdapter(t, adapter, nil)

			assert.Empty(t, adapter.Write(context.Background(), key, []byte("hello world"), nil))
			objGenerations, err := getTestGCSGenerations(client, key)
			if err != nil {
				t.Error(err)
				t.Fail()
				return
			}
			assert.Len(t, objGenerations, 2)
		})

		t.Run("should return error when retention mode is invalid", func(t *testing.T) {
			retainMode := randomKey()

			err := adapter.Write(context.Background(), randomKey(), []byte("hello world"), &adapters.GCSWriteConfig{
				RetainUntil:   ptr.Time(time.Now().Add(2 * time.Hour)),
				RetentionMode: adapters.GCSObjectRetainMode(retainMode),
			})
			assert.EqualError(t, err, fmt.Sprintf("invalid retention mode %s", retainMode))

		})

		t.Run("should use default values when config is nil or empty", func(t *testing.T) {
			keys := []string{
				randomKey(),
				randomKey(),
			}
			t.Cleanup(func() {
				for _, key := range keys {
					_ = adapter.Delete(context.Background(), key, false)
				}
			})

			assert.Empty(t, adapter.Write(context.Background(), keys[0], []byte("hello world"), nil))
			attrs, _ := client.Object(keys[0]).Attrs(context.Background())
			vis, _ := adapter.Visibility(context.Background(), keys[0])
			assert.Empty(t, attrs.Retention)
			assert.Empty(t, attrs.Metadata)
			assert.Equal(t, adapters.VisibilityPrivate, vis)

			assert.Empty(t, adapter.Write(context.Background(), keys[1], []byte("hello world"), &adapters.GCSWriteConfig{}))
			attrs, _ = client.Object(keys[1]).Attrs(context.Background())
			vis, _ = adapter.Visibility(context.Background(), keys[1])
			assert.Empty(t, attrs.Retention)
			assert.Empty(t, attrs.Metadata)
			assert.Equal(t, adapters.VisibilityPrivate, vis)
		})

		t.Run("should use provided config for the object", func(t *testing.T) {
			key := randomKey()
			t.Cleanup(func() {
				_ = adapter.Delete(context.Background(), key, false)
			})
			retainUntil := time.Now().Add(30 * time.Second)

			config := &adapters.GCSWriteConfig{
				Visibility: adapters.VisibilityPublic,
				Metadata: map[string]string{
					"hello": "world",
				},
				RetentionMode: adapters.GCSObjectRetainUnlocked,
				RetainUntil:   &retainUntil,
			}

			assert.Empty(t, adapter.Write(context.Background(), key, []byte("hello world"), config))
			attrs, _ := client.Object(key).Attrs(context.Background())
			vis, _ := adapter.Visibility(context.Background(), key)
			assert.NotEmpty(t, attrs.Retention)
			assert.Equal(t, retainUntil.Unix(), attrs.RetentionExpirationTime.Unix())
			assert.Equal(t, retainUntil.Unix(), attrs.Retention.RetainUntil.Unix())
			assert.Equal(t, string(adapters.GCSObjectRetainUnlocked), attrs.Retention.Mode)
			assert.Equal(t, "world", attrs.Metadata["hello"])
			assert.Equal(t, adapters.VisibilityPublic, vis)
		})

		t.Run("should return error when visibility mode is invalid", func(t *testing.T) {
			err := adapter.Write(context.Background(), randomKey(), []byte("hello"), &adapters.GCSWriteConfig{
				Visibility: adapters.VisibilityMode(randomKey()),
			})
			assert.ErrorIs(t, err, adapters.ErrInvalidVisibilityMode)
		})
	})

	t.Run("WriteSteam", func(t *testing.T) {
		t.Run("should return error when context deadline exceeds", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
			defer cancel()

			assert.ErrorIs(t, adapter.WriteStream(ctx, randomKey(), strings.NewReader("hello world"), nil), context.DeadlineExceeded)
		})

		t.Run("should create new object if it does not exist", func(t *testing.T) {
			key := randomKey()
			t.Cleanup(func() {
				_ = adapter.Delete(context.Background(), key, false)
			})

			exists, _ := adapter.Exists(context.Background(), key)
			assert.False(t, exists)
			assert.Empty(t, adapter.WriteStream(context.Background(), key, strings.NewReader("hello world"), nil))
			exists, _ = adapter.Exists(context.Background(), key)
			assert.True(t, exists)
		})

		t.Run("should create new version if object exists", func(t *testing.T) {
			key := setupTestFileForGCSAdapter(t, adapter, nil)

			assert.Empty(t, adapter.WriteStream(context.Background(), key, strings.NewReader("hello world"), nil))
			objGenerations, err := getTestGCSGenerations(client, key)
			if err != nil {
				t.Error(err)
				t.Fail()
				return
			}
			assert.Len(t, objGenerations, 2)
		})

		t.Run("should return error when retention mode is invalid", func(t *testing.T) {
			retainMode := randomKey()

			err := adapter.WriteStream(context.Background(), randomKey(), strings.NewReader("hello world"), &adapters.GCSWriteConfig{
				RetainUntil:   ptr.Time(time.Now().Add(2 * time.Hour)),
				RetentionMode: adapters.GCSObjectRetainMode(retainMode),
			})
			assert.EqualError(t, err, fmt.Sprintf("invalid retention mode %s", retainMode))

		})

		t.Run("should use default values when config is nil or empty", func(t *testing.T) {
			keys := []string{
				randomKey(),
				randomKey(),
			}
			t.Cleanup(func() {
				for _, key := range keys {
					_ = adapter.Delete(context.Background(), key, false)
				}
			})

			assert.Empty(t, adapter.WriteStream(context.Background(), keys[0], strings.NewReader("hello world"), nil))
			attrs, _ := client.Object(keys[0]).Attrs(context.Background())
			vis, _ := adapter.Visibility(context.Background(), keys[0])
			assert.Empty(t, attrs.Retention)
			assert.Empty(t, attrs.Metadata)
			assert.Equal(t, adapters.VisibilityPrivate, vis)

			assert.Empty(t, adapter.WriteStream(context.Background(), keys[1], strings.NewReader("hello world"), &adapters.GCSWriteConfig{}))
			attrs, _ = client.Object(keys[1]).Attrs(context.Background())
			vis, _ = adapter.Visibility(context.Background(), keys[1])
			assert.Empty(t, attrs.Retention)
			assert.Empty(t, attrs.Metadata)
			assert.Equal(t, adapters.VisibilityPrivate, vis)
		})

		t.Run("should use provided config for the object", func(t *testing.T) {
			key := randomKey()
			t.Cleanup(func() {
				_ = adapter.Delete(context.Background(), key, false)
			})
			retainUntil := time.Now().Add(30 * time.Second)

			config := &adapters.GCSWriteConfig{
				Visibility: adapters.VisibilityPublic,
				Metadata: map[string]string{
					"hello": "world",
				},
				RetentionMode: adapters.GCSObjectRetainUnlocked,
				RetainUntil:   &retainUntil,
			}

			assert.Empty(t, adapter.WriteStream(context.Background(), key, strings.NewReader("hello world"), config))
			attrs, _ := client.Object(key).Attrs(context.Background())
			vis, _ := adapter.Visibility(context.Background(), key)
			assert.NotEmpty(t, attrs.Retention)
			assert.Equal(t, retainUntil.Unix(), attrs.RetentionExpirationTime.Unix())
			assert.Equal(t, retainUntil.Unix(), attrs.Retention.RetainUntil.Unix())
			assert.Equal(t, string(adapters.GCSObjectRetainUnlocked), attrs.Retention.Mode)
			assert.Equal(t, "world", attrs.Metadata["hello"])
			assert.Equal(t, adapters.VisibilityPublic, vis)
		})

		t.Run("should return error when stream is nil", func(t *testing.T) {
			assert.ErrorIs(t, adapter.WriteStream(context.Background(), randomKey(), nil, nil), adapters.ErrNilReader)
		})

		t.Run("should return error when visibility mode is invalid", func(t *testing.T) {
			err := adapter.WriteStream(context.Background(), randomKey(), strings.NewReader("hello"), &adapters.GCSWriteConfig{
				Visibility: adapters.VisibilityMode(randomKey()),
			})
			assert.ErrorIs(t, err, adapters.ErrInvalidVisibilityMode)
		})
	})

	t.Run("Visibility", func(t *testing.T) {
		key := setupTestFileForGCSAdapter(t, adapter, nil)
		_ = adapter.Write(context.Background(), key, []byte("updated"), nil)
		objGenerations, err := getTestGCSGenerations(client, key)
		if err != nil {
			t.Error(err)
			t.Fail()
			return
		}
		olderVersion := objGenerations[1]
		_ = adapter.SetVisibility(context.Background(), key+"?"+adapters.VersionIdKey+"="+olderVersion, adapters.VisibilityPublic)

		t.Run("should return error when path is invalid url", func(t *testing.T) {
			vis, err := adapter.Visibility(context.Background(), "http://test:abc{DEf1=ghi@localhost:21/dir")
			assert.Empty(t, vis)
			urlErr := new(url.Error)
			assert.ErrorAs(t, err, &urlErr)
			assert.Equal(t, "parse", urlErr.Op)
			assert.EqualError(t, urlErr.Err, "net/url: invalid userinfo")
		})

		t.Run("should return error when path is empty", func(t *testing.T) {
			vis, err := adapter.Visibility(context.Background(), "")
			assert.Empty(t, vis)
			assert.EqualError(t, err, "path is required")
		})

		t.Run("should return error when context deadline exceeds", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
			defer cancel()

			vis, err := adapter.Visibility(ctx, randomKey())
			assert.Empty(t, vis)
			assert.ErrorIs(t, err, context.DeadlineExceeded)
		})

		t.Run("should return error when object does not exist", func(t *testing.T) {
			vis, err := adapter.Visibility(context.Background(), randomKey())
			assert.Empty(t, vis)
			assert.ErrorIs(t, err, storage.ErrObjectNotExist)
		})

		t.Run("should return error when failed to parse version id", func(t *testing.T) {
			vis, err := adapter.Visibility(context.Background(), randomKey()+"?"+adapters.VersionIdKey+"="+randomKey())
			assert.Empty(t, vis)
			strErr := new(strconv.NumError)
			assert.ErrorAs(t, err, &strErr)
		})

		t.Run("should return error when version id is invalid", func(t *testing.T) {
			vis, err := adapter.Visibility(context.Background(), randomKey()+"?"+adapters.VersionIdKey+"="+strconv.Itoa(rand.Int()))
			assert.Empty(t, vis)
			assert.ErrorIs(t, err, storage.ErrObjectNotExist)
		})

		t.Run("should return visibility of latest version when not specified", func(t *testing.T) {
			vis, err := adapter.Visibility(context.Background(), key)
			assert.Empty(t, err)
			assert.Equal(t, adapters.VisibilityPrivate, vis)
		})

		t.Run("should return visibility of the specified version id", func(t *testing.T) {
			vis, err := adapter.Visibility(context.Background(), key+"?"+adapters.VersionIdKey+"="+olderVersion)
			assert.Empty(t, err)
			assert.Equal(t, adapters.VisibilityPublic, vis)
		})
	})

	t.Run("Size", func(t *testing.T) {
		key := setupTestFileForGCSAdapter(t, adapter, nil)
		_ = adapter.Write(context.Background(), key, []byte("updated"), nil)
		objGenerations, err := getTestGCSGenerations(client, key)
		if err != nil {
			t.Error(err)
			t.Fail()
			return
		}
		olderVersion := objGenerations[1]

		t.Run("should return error when path is invalid url", func(t *testing.T) {
			size, err := adapter.Size(context.Background(), "http://test:abc{DEf1=ghi@localhost:21/dir")
			assert.Zero(t, size)
			urlErr := new(url.Error)
			assert.ErrorAs(t, err, &urlErr)
			assert.Equal(t, "parse", urlErr.Op)
			assert.EqualError(t, urlErr.Err, "net/url: invalid userinfo")
		})

		t.Run("should return error when path is empty", func(t *testing.T) {
			size, err := adapter.Size(context.Background(), "")
			assert.Zero(t, size)
			assert.EqualError(t, err, "path is required")
		})

		t.Run("should return error when context deadline exceeds", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
			defer cancel()

			size, err := adapter.Size(ctx, randomKey())
			assert.Equal(t, uint(0), size)
			assert.ErrorIs(t, err, context.DeadlineExceeded)
		})

		t.Run("should return error when object does not exist", func(t *testing.T) {
			size, err := adapter.Size(context.Background(), randomKey())
			assert.Equal(t, uint(0), size)
			assert.ErrorIs(t, err, storage.ErrObjectNotExist)
		})

		t.Run("should return error when failed to parse version id", func(t *testing.T) {
			size, err := adapter.Size(context.Background(), randomKey()+"?"+adapters.VersionIdKey+"="+randomKey())
			assert.Equal(t, uint(0), size)
			strErr := new(strconv.NumError)
			assert.ErrorAs(t, err, &strErr)
		})

		t.Run("should return error when version id is invalid", func(t *testing.T) {
			size, err := adapter.Size(context.Background(), randomKey()+"?"+adapters.VersionIdKey+"="+strconv.Itoa(rand.Int()))
			assert.Equal(t, uint(0), size)
			assert.ErrorIs(t, err, storage.ErrObjectNotExist)
		})

		t.Run("should return visibility of latest version when not specified", func(t *testing.T) {
			size, err := adapter.Size(context.Background(), key)
			assert.Empty(t, err)
			assert.Equal(t, uint(7), size)
		})

		t.Run("should return visibility of the specified version id", func(t *testing.T) {
			size, err := adapter.Size(context.Background(), key+"?"+adapters.VersionIdKey+"="+olderVersion)
			assert.Empty(t, err)
			assert.Equal(t, uint(11), size)
		})
	})

	t.Run("SetVisibility", func(t *testing.T) {
		t.Run("should return error when path is invalid url", func(t *testing.T) {
			err := adapter.SetVisibility(context.Background(), "http://test:abc{DEf1=ghi@localhost:21/dir", adapters.VisibilityPrivate)
			urlErr := new(url.Error)
			assert.ErrorAs(t, err, &urlErr)
			assert.Equal(t, "parse", urlErr.Op)
			assert.EqualError(t, urlErr.Err, "net/url: invalid userinfo")
		})

		t.Run("should return error when path is empty", func(t *testing.T) {
			err := adapter.SetVisibility(context.Background(), "", adapters.VisibilityPrivate)
			assert.EqualError(t, err, "path is required")
		})

		t.Run("should return error when context deadline exceeds", func(t *testing.T) {
			key := setupTestFileForGCSAdapter(t, adapter, nil)
			ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
			defer cancel()

			assert.ErrorIs(t, adapter.SetVisibility(ctx, key, adapters.VisibilityPrivate), context.DeadlineExceeded)
		})

		t.Run("should return error when invalid visibility mode is sent", func(t *testing.T) {
			assert.ErrorIs(t, adapter.SetVisibility(context.Background(), randomKey(), adapters.VisibilityMode(randomKey())), adapters.ErrInvalidVisibilityMode)
		})

		t.Run("should return error when object does not exist", func(t *testing.T) {
			assert.ErrorIs(t, adapter.SetVisibility(context.Background(), randomKey(), adapters.VisibilityPrivate), storage.ErrObjectNotExist)
		})

		t.Run("should use latest version if version id is not specified", func(t *testing.T) {
			key := setupTestFileForGCSAdapter(t, adapter, nil)
			_ = adapter.Write(context.Background(), key, []byte("updated"), nil)
			objGenerations, err := getTestGCSGenerations(client, key)
			if err != nil {
				t.Error(err)
				t.Fail()
				return
			}
			newerVersion, olderVersion := objGenerations[0], objGenerations[1]

			vis, _ := adapter.Visibility(context.Background(), key+"?"+adapters.VersionIdKey+"="+newerVersion)
			assert.Equal(t, adapters.VisibilityPrivate, vis)
			vis, _ = adapter.Visibility(context.Background(), key+"?"+adapters.VersionIdKey+"="+olderVersion)
			assert.Equal(t, adapters.VisibilityPrivate, vis)
			assert.Empty(t, adapter.SetVisibility(context.Background(), key, adapters.VisibilityPublic))
			vis, _ = adapter.Visibility(context.Background(), key+"?"+adapters.VersionIdKey+"="+newerVersion)
			assert.Equal(t, adapters.VisibilityPublic, vis)
			vis, _ = adapter.Visibility(context.Background(), key+"?"+adapters.VersionIdKey+"="+olderVersion)
			assert.Equal(t, adapters.VisibilityPrivate, vis)
		})

		t.Run("should return error when failed to parse version id", func(t *testing.T) {
			err := adapter.SetVisibility(context.Background(), randomKey()+"?"+adapters.VersionIdKey+"="+randomKey(), adapters.VisibilityPublic)
			strErr := new(strconv.NumError)
			assert.ErrorAs(t, err, &strErr)
		})

		t.Run("should return error when version id is incorrect", func(t *testing.T) {
			key := setupTestFileForGCSAdapter(t, adapter, nil)
			err := adapter.SetVisibility(context.Background(), key+"?"+adapters.VersionIdKey+"="+strconv.Itoa(rand.Int()), adapters.VisibilityPrivate)
			assert.ErrorIs(t, err, storage.ErrObjectNotExist)
		})

		t.Run("should set visibility of specified version", func(t *testing.T) {
			key := setupTestFileForGCSAdapter(t, adapter, nil)
			_ = adapter.Write(context.Background(), key, []byte("updated"), nil)
			objGenerations, err := getTestGCSGenerations(client, key)
			if err != nil {
				t.Error(err)
				t.Fail()
				return
			}
			newerVersion, olderVersion := objGenerations[0], objGenerations[1]

			vis, _ := adapter.Visibility(context.Background(), key+"?"+adapters.VersionIdKey+"="+newerVersion)
			assert.Equal(t, adapters.VisibilityPrivate, vis)
			vis, _ = adapter.Visibility(context.Background(), key+"?"+adapters.VersionIdKey+"="+olderVersion)
			assert.Equal(t, adapters.VisibilityPrivate, vis)
			assert.Empty(t, adapter.SetVisibility(context.Background(), key+"?"+adapters.VersionIdKey+"="+olderVersion, adapters.VisibilityPublic))
			vis, _ = adapter.Visibility(context.Background(), key+"?"+adapters.VersionIdKey+"="+newerVersion)
			assert.Equal(t, adapters.VisibilityPrivate, vis)
			vis, _ = adapter.Visibility(context.Background(), key+"?"+adapters.VersionIdKey+"="+olderVersion)
			assert.Equal(t, adapters.VisibilityPublic, vis)
		})

		t.Run("should return error when visibility mode is invalid", func(t *testing.T) {
			err := adapter.SetVisibility(context.Background(), randomKey(), adapters.VisibilityMode(randomKey()))
			assert.ErrorIs(t, err, adapters.ErrInvalidVisibilityMode)
		})
	})

	t.Run("Read", func(t *testing.T) {
		key := setupTestFileForGCSAdapter(t, adapter, nil)
		_ = adapter.Write(context.Background(), key, []byte("updated"), nil)
		objGenerations, err := getTestGCSGenerations(client, key)
		if err != nil {
			t.Error(err)
			t.Fail()
			return
		}
		olderVersion := objGenerations[1]

		t.Run("should return error when path is invalid url", func(t *testing.T) {
			content, err := adapter.Read(context.Background(), "http://test:abc{DEf1=ghi@localhost:21/dir")
			assert.Empty(t, content)
			urlErr := new(url.Error)
			assert.ErrorAs(t, err, &urlErr)
			assert.Equal(t, "parse", urlErr.Op)
			assert.EqualError(t, urlErr.Err, "net/url: invalid userinfo")
		})

		t.Run("should return error when path is empty", func(t *testing.T) {
			content, err := adapter.Read(context.Background(), "")
			assert.Empty(t, content)
			assert.EqualError(t, err, "path is required")
		})

		t.Run("should return error when context deadline exceeds", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
			defer cancel()

			content, err := adapter.Read(ctx, randomKey())
			assert.Empty(t, content)
			assert.ErrorIs(t, err, context.DeadlineExceeded)
		})

		t.Run("should return error when object does not exist", func(t *testing.T) {
			content, err := adapter.Read(context.Background(), randomKey())
			assert.Empty(t, content)
			assert.ErrorIs(t, err, storage.ErrObjectNotExist)
		})

		t.Run("should return error when failed to parse version id", func(t *testing.T) {
			content, err := adapter.Read(context.Background(), randomKey()+"?"+adapters.VersionIdKey+"="+randomKey())
			assert.Empty(t, content)
			strErr := new(strconv.NumError)
			assert.ErrorAs(t, err, &strErr)
		})

		t.Run("should return error when version id is invalid", func(t *testing.T) {
			content, err := adapter.Read(context.Background(), randomKey()+"?"+adapters.VersionIdKey+"="+strconv.Itoa(rand.Int()))
			assert.Empty(t, content)
			assert.ErrorIs(t, err, storage.ErrObjectNotExist)
		})

		t.Run("should return contents of latest version when not specified", func(t *testing.T) {
			content, err := adapter.Read(context.Background(), key)
			assert.Empty(t, err)
			assert.Equal(t, []byte("updated"), content)
		})

		t.Run("should return contents of the specified version id", func(t *testing.T) {
			content, err := adapter.Read(context.Background(), key+"?"+adapters.VersionIdKey+"="+olderVersion)
			assert.Empty(t, err)
			assert.Equal(t, []byte("hello world"), content)
		})
	})

	t.Run("ReadStream", func(t *testing.T) {
		key := setupTestFileForGCSAdapter(t, adapter, nil)
		_ = adapter.Write(context.Background(), key, []byte("updated"), nil)
		objGenerations, err := getTestGCSGenerations(client, key)
		if err != nil {
			t.Error(err)
			t.Fail()
			return
		}
		olderVersion := objGenerations[1]

		t.Run("should return error when path is invalid url", func(t *testing.T) {
			reader, err := adapter.ReadStream(context.Background(), "http://test:abc{DEf1=ghi@localhost:21/dir")
			assert.Empty(t, reader)
			urlErr := new(url.Error)
			assert.ErrorAs(t, err, &urlErr)
			assert.Equal(t, "parse", urlErr.Op)
			assert.EqualError(t, urlErr.Err, "net/url: invalid userinfo")
		})

		t.Run("should return error when path is empty", func(t *testing.T) {
			reader, err := adapter.ReadStream(context.Background(), "")
			assert.Empty(t, reader)
			assert.EqualError(t, err, "path is required")
		})

		t.Run("should return error when context deadline exceeds", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
			defer cancel()

			reader, err := adapter.ReadStream(ctx, randomKey())
			assert.Empty(t, reader)
			assert.ErrorIs(t, err, context.DeadlineExceeded)
		})

		t.Run("should return error when object does not exist", func(t *testing.T) {
			reader, err := adapter.ReadStream(context.Background(), randomKey())
			assert.Empty(t, reader)
			assert.ErrorIs(t, err, storage.ErrObjectNotExist)
		})

		t.Run("should return error when failed to parse version id", func(t *testing.T) {
			reader, err := adapter.ReadStream(context.Background(), randomKey()+"?"+adapters.VersionIdKey+"="+randomKey())
			assert.Empty(t, reader)
			strErr := new(strconv.NumError)
			assert.ErrorAs(t, err, &strErr)
		})

		t.Run("should return error when version id is invalid", func(t *testing.T) {
			reader, err := adapter.ReadStream(context.Background(), randomKey()+"?"+adapters.VersionIdKey+"="+strconv.Itoa(rand.Int()))
			assert.Empty(t, reader)
			assert.ErrorIs(t, err, storage.ErrObjectNotExist)
		})

		t.Run("should return contents of latest version when not specified", func(t *testing.T) {
			reader, err := adapter.ReadStream(context.Background(), key)
			assert.Empty(t, err)
			defer func(reader io.ReadCloser) {
				if reader != nil {
					_ = reader.Close()
				}
			}(reader)

			content, err := io.ReadAll(reader)
			assert.Empty(t, err)
			assert.Equal(t, []byte("updated"), content)
		})

		t.Run("should return contents of the specified version id", func(t *testing.T) {
			reader, err := adapter.ReadStream(context.Background(), key+"?"+adapters.VersionIdKey+"="+olderVersion)
			assert.Empty(t, err)
			defer func(reader io.ReadCloser) {
				_ = reader.Close()
			}(reader)

			content, err := io.ReadAll(reader)
			assert.Empty(t, err)
			assert.Equal(t, []byte("hello world"), content)
		})
	})

	t.Run("Move", func(t *testing.T) {
		t.Run("should return error when context deadline exceeds", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
			defer cancel()

			assert.ErrorIs(t, adapter.Move(ctx, randomKey(), randomKey()), context.DeadlineExceeded)
		})

		t.Run("should return error when source path does not exist", func(t *testing.T) {
			assert.ErrorIs(t, adapter.Move(context.Background(), randomKey(), randomKey()), storage.ErrObjectNotExist)
		})

		t.Run("should not return error for valid inputs", func(t *testing.T) {
			key := setupTestFileForGCSAdapter(t, adapter, nil)
			newKey := randomKey()
			t.Cleanup(func() {
				_ = adapter.Delete(context.Background(), newKey, false)
			})

			exists, _ := adapter.Exists(context.Background(), key)
			assert.True(t, exists)
			exists, _ = adapter.Exists(context.Background(), newKey)
			assert.False(t, exists)
			assert.Empty(t, adapter.Move(context.Background(), key, newKey))
			exists, _ = adapter.Exists(context.Background(), key)
			assert.False(t, exists)
			exists, _ = adapter.Exists(context.Background(), newKey)
			assert.True(t, exists)
		})
	})

	t.Run("MimeType", func(t *testing.T) {
		key := setupTestFileForGCSAdapter(t, adapter, nil)
		pdfResponse, err := http.Get("https://pdfobject.com/pdf/sample.pdf")
		if err != nil {
			t.Error(err)
			t.Fail()
			return
		}
		defer func(Body io.ReadCloser) {
			_ = Body.Close()
		}(pdfResponse.Body)

		t.Run("should return error when path is invalid url", func(t *testing.T) {
			mimeType, err := adapter.MimeType(context.Background(), "http://test:abc{DEf1=ghi@localhost:21/dir")
			assert.Empty(t, mimeType)
			urlErr := new(url.Error)
			assert.ErrorAs(t, err, &urlErr)
			assert.Equal(t, "parse", urlErr.Op)
			assert.EqualError(t, urlErr.Err, "net/url: invalid userinfo")
		})

		t.Run("should return error when path is empty", func(t *testing.T) {
			mimeType, err := adapter.MimeType(context.Background(), "")
			assert.Empty(t, mimeType)
			assert.EqualError(t, err, "path is required")
		})

		pdfBytes, err := io.ReadAll(pdfResponse.Body)
		if err != nil {
			t.Error(err)
			t.Fail()
			return
		}
		_ = adapter.Write(context.Background(), key, pdfBytes, nil)
		objGenerations, err := getTestGCSGenerations(client, key)
		if err != nil {
			t.Error(err)
			t.Fail()
			return
		}
		olderVersion := objGenerations[1]

		t.Run("should return error when context deadline exceeds", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
			defer cancel()

			mimeType, err := adapter.MimeType(ctx, randomKey())
			assert.Empty(t, mimeType)
			assert.ErrorIs(t, err, context.DeadlineExceeded)
		})

		t.Run("should return error when object does not exist", func(t *testing.T) {
			mimeType, err := adapter.MimeType(context.Background(), randomKey())
			assert.Empty(t, mimeType)
			assert.ErrorIs(t, err, storage.ErrObjectNotExist)
		})

		t.Run("should return error when failed to parse version id", func(t *testing.T) {
			mimeType, err := adapter.MimeType(context.Background(), randomKey()+"?"+adapters.VersionIdKey+"="+randomKey())
			assert.Empty(t, mimeType)
			strErr := new(strconv.NumError)
			assert.ErrorAs(t, err, &strErr)
		})

		t.Run("should return error when version id is invalid", func(t *testing.T) {
			mimeType, err := adapter.MimeType(context.Background(), randomKey()+"?"+adapters.VersionIdKey+"="+strconv.Itoa(rand.Int()))
			assert.Empty(t, mimeType)
			assert.ErrorIs(t, err, storage.ErrObjectNotExist)
		})

		t.Run("should return mime type of latest version when not specified", func(t *testing.T) {
			mimeType, err := adapter.MimeType(context.Background(), key)
			assert.Empty(t, err)
			assert.Regexp(t, `^application/pdf`, mimeType)
		})

		t.Run("should return mime type of the specified version id", func(t *testing.T) {
			mimeType, err := adapter.MimeType(context.Background(), key+"?"+adapters.VersionIdKey+"="+olderVersion)
			assert.Empty(t, err)
			assert.Regexp(t, `^text/plain`, mimeType)
		})
	})

	t.Run("ListContents", func(t *testing.T) {
		t.Run("should return error when context deadline exceeds", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
			defer cancel()

			files, err := adapter.ListContents(ctx, randomKey(), false)
			assert.Empty(t, files)
			assert.ErrorIs(t, err, context.DeadlineExceeded)
		})

		t.Run("should treat path as search prefix", func(t *testing.T) {
			prefix := randomKey()
			keys := []string{
				prefix + "-" + randomKey(),
				prefix + "-" + randomKey(),
				prefix + "-" + randomKey(),
			}
			for _, key := range keys {
				_ = adapter.Write(context.Background(), key, []byte("hello world"), nil)
			}
			t.Cleanup(func() {
				for _, key := range keys {
					_ = adapter.Delete(context.Background(), key, false)
				}
			})

			files, err := adapter.ListContents(context.Background(), prefix, false)
			assert.Len(t, files, 3)
			assert.Empty(t, err)
			for _, key := range keys {
				assert.Contains(t, files, key)
			}
		})

		t.Run("should return files in the base directory if prefix is empty or dot when recursive is unset", func(t *testing.T) {
			baseDir := randomKey()
			keys := []string{
				randomKey(),
				baseDir + "/" + randomKey(),
				baseDir + "/" + randomKey(),
				baseDir + "/" + randomKey(),
			}
			for _, key := range keys {
				_ = adapter.Write(context.Background(), key, []byte("hello world"), nil)
			}
			t.Cleanup(func() {
				for _, key := range keys {
					_ = adapter.Delete(context.Background(), key, false)
				}
			})

			files, err := adapter.ListContents(context.Background(), "", false)
			assert.Empty(t, err)
			assert.GreaterOrEqual(t, len(files), 2)
			assert.Contains(t, files, keys[0])
			assert.Contains(t, files, baseDir+"/")

			files, err = adapter.ListContents(context.Background(), ".", false)
			assert.Empty(t, err)
			assert.GreaterOrEqual(t, len(files), 2)
			assert.Contains(t, files, keys[0])
			assert.Contains(t, files, baseDir+"/")
		})

		t.Run("should return all the files recursively when recursive is unset", func(t *testing.T) {
			baseDir := randomKey()
			keys := []string{
				randomKey(),
				baseDir + "/" + randomKey(),
				baseDir + "/" + randomKey() + "/" + randomKey(),
				baseDir + "/" + randomKey() + "/" + randomKey() + "/" + randomKey(),
			}
			for _, key := range keys {
				_ = adapter.Write(context.Background(), key, []byte("hello world"), nil)
			}
			t.Cleanup(func() {
				for _, key := range keys {
					_ = adapter.Delete(context.Background(), key, false)
				}
			})

			files, err := adapter.ListContents(context.Background(), "", true)
			assert.Empty(t, err)
			assert.GreaterOrEqual(t, len(files), 4)
			for _, key := range keys {
				assert.Contains(t, files, key)
			}

			files, err = adapter.ListContents(context.Background(), baseDir, true)
			assert.Empty(t, err)
			assert.Len(t, files, 3)
			for id, key := range keys {
				if id == 0 {
					continue
				}
				assert.Contains(t, files, key)
			}

		})
	})

	t.Run("LastModified", func(t *testing.T) {
		t.Run("should return error when context deadline exceeds", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
			defer cancel()

			modTime, err := adapter.LastModified(ctx, randomKey())
			assert.Empty(t, modTime)
			assert.ErrorIs(t, err, context.DeadlineExceeded)
		})

		t.Run("should return error when object does not exist", func(t *testing.T) {
			modTime, err := adapter.LastModified(context.Background(), randomKey())
			assert.Empty(t, modTime)
			assert.ErrorIs(t, err, storage.ErrObjectNotExist)
		})

		t.Run("should return last modified time of latest version when not specified", func(t *testing.T) {
			key := setupTestFileForGCSAdapter(t, adapter, nil)

			oldTime, err := adapter.LastModified(context.Background(), key)
			assert.Empty(t, err)
			assert.NotEmpty(t, oldTime)

			time.Sleep(10 * time.Second)

			_ = adapter.Write(context.Background(), key, []byte("updated"), nil)

			newTime, err := adapter.LastModified(context.Background(), key)
			assert.Empty(t, err)
			assert.NotEmpty(t, newTime)
			assert.True(t, newTime.After(*oldTime))
		})
	})

	t.Run("GetTemporaryUrl", func(t *testing.T) {
		t.Run("should return unsupported error", func(t *testing.T) {
			tempUrl, httpHeaders, err := adapter.GetTemporaryUrl(context.Background(), randomKey(), nil)
			assert.Empty(t, tempUrl)
			assert.Empty(t, httpHeaders)
			assert.ErrorIs(t, err, errors.ErrUnsupported)
		})
	})

	t.Run("GetPublicUrl", func(t *testing.T) {
		t.Run("should return error when context deadline exceeds", func(t *testing.T) {
			key := setupTestFileForGCSAdapter(t, adapter, nil)
			ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
			defer cancel()

			publicUrl, httpHeaders, err := adapter.GetPublicUrl(ctx, key, nil)
			assert.Empty(t, publicUrl)
			assert.Empty(t, httpHeaders)
			assert.ErrorIs(t, err, context.DeadlineExceeded)
		})

		t.Run("should use default values when config is nil or empty struct", func(t *testing.T) {
			key := randomKey()
			publicUrl, httpHeaders, err := adapter.GetPublicUrl(context.Background(), key, nil)
			assert.Empty(t, err)
			assert.Empty(t, httpHeaders)
			query := publicUrl.Query()
			assert.Equal(t, "https", publicUrl.Scheme)
			assert.Equal(t, "storage.googleapis.com", publicUrl.Host)
			assert.Equal(t, "/gofsx-testing/"+key, publicUrl.Path)
			assert.Len(t, query, 3)
			assert.True(t, query.Has("Expires"))
			assert.True(t, query.Has("GoogleAccessId"))
			assert.True(t, query.Has("Signature"))

			publicUrl, httpHeaders, err = adapter.GetPublicUrl(context.Background(), key, &storage.SignedURLOptions{})
			assert.Empty(t, err)
			assert.Empty(t, httpHeaders)
			query = publicUrl.Query()
			assert.Equal(t, "https", publicUrl.Scheme)
			assert.Equal(t, "storage.googleapis.com", publicUrl.Host)
			assert.Equal(t, "/gofsx-testing/"+key, publicUrl.Path)
			assert.Len(t, query, 3)
			assert.True(t, query.Has("Expires"))
			assert.True(t, query.Has("GoogleAccessId"))
			assert.True(t, query.Has("Signature"))
		})

		t.Run("should return error for invalid signed options", func(t *testing.T) {
			publicUrl, httpHeaders, err := adapter.GetPublicUrl(context.Background(), randomKey(), &storage.SignedURLOptions{
				Method:  randomKey(),
				Expires: time.Now(),
			})
			assert.Empty(t, publicUrl)
			assert.Empty(t, httpHeaders)
			assert.NotEmpty(t, err)
		})

		t.Run("should return signed public url for key with PUT method", func(t *testing.T) {
			key := randomKey()
			expiresTime := time.Now().Add(20 * time.Minute)
			publicUrl, httpHeaders, err := adapter.GetPublicUrl(context.Background(), key, &storage.SignedURLOptions{
				Method:  http.MethodPut,
				Expires: expiresTime,
			})
			assert.Empty(t, httpHeaders)
			assert.Empty(t, err)
			query := publicUrl.Query()
			assert.Equal(t, "https", publicUrl.Scheme)
			assert.Equal(t, "storage.googleapis.com", publicUrl.Host)
			assert.Equal(t, "/gofsx-testing/"+key, publicUrl.Path)
			assert.Len(t, query, 3)
			assert.True(t, query.Has("Expires"))
			assert.True(t, query.Has("GoogleAccessId"))
			assert.True(t, query.Has("Signature"))
		})
	})

	t.Run("GetClient", func(t *testing.T) {
		t.Run("should return bucket handle", func(t *testing.T) {
			var client any = adapter.GetClient()
			_, ok := client.(*storage.BucketHandle)
			assert.True(t, ok)
		})
	})

	t.Run("Exists", func(t *testing.T) {
		t.Run("should return error when path is invalid url", func(t *testing.T) {
			exists, err := adapter.Exists(context.Background(), "http://test:abc{DEf1=ghi@localhost:21/dir")
			assert.False(t, exists)
			urlErr := new(url.Error)
			assert.ErrorAs(t, err, &urlErr)
			assert.Equal(t, "parse", urlErr.Op)
			assert.EqualError(t, urlErr.Err, "net/url: invalid userinfo")
		})

		t.Run("should return error when path is empty", func(t *testing.T) {
			exists, err := adapter.Exists(context.Background(), "")
			assert.False(t, exists)
			assert.EqualError(t, err, "path is required")
		})

		t.Run("should return error when context deadline exceeds", func(t *testing.T) {
			key := setupTestFileForGCSAdapter(t, adapter, nil)
			ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
			defer cancel()

			exists, err := adapter.Exists(ctx, key)
			assert.False(t, exists)
			assert.ErrorIs(t, err, context.DeadlineExceeded)
		})

		t.Run("should return error when generation parsing is failed", func(t *testing.T) {
			exists, err := adapter.Exists(context.Background(), randomKey()+"?"+adapters.VersionIdKey+"=hello")
			assert.False(t, exists)
			numErr := new(strconv.NumError)
			assert.ErrorAs(t, err, &numErr)
		})

		t.Run("should return false for non existing file", func(t *testing.T) {
			exists, err := adapter.Exists(context.Background(), randomKey())
			assert.False(t, exists)
			assert.Empty(t, err)
		})

		t.Run("should return true for existing file", func(t *testing.T) {
			key := setupTestFileForGCSAdapter(t, adapter, nil)
			exists, err := adapter.Exists(context.Background(), key)
			assert.True(t, exists)
			assert.Empty(t, err)
		})

		t.Run("should return true if generation exists and false otherwise", func(t *testing.T) {
			key := setupTestFileForGCSAdapter(t, adapter, nil)
			attrs, _ := client.Object(key).Attrs(context.Background())

			exists, err := adapter.Exists(context.Background(), key+"?"+adapters.VersionIdKey+"="+strconv.Itoa(int(attrs.Generation)))
			assert.True(t, exists)
			assert.Empty(t, err)

			exists, err = adapter.Exists(context.Background(), key+"?"+adapters.VersionIdKey+"="+strconv.Itoa(rand.Int()))
			assert.False(t, exists)
			assert.Empty(t, err)
		})
	})

	t.Run("Delete", func(t *testing.T) {
		t.Run("should return error when path is invalid url", func(t *testing.T) {
			err := adapter.Delete(context.Background(), "http://test:abc{DEf1=ghi@localhost:21/dir", false)
			urlErr := new(url.Error)
			assert.ErrorAs(t, err, &urlErr)
			assert.Equal(t, "parse", urlErr.Op)
			assert.EqualError(t, urlErr.Err, "net/url: invalid userinfo")
		})

		t.Run("should return error when path is empty", func(t *testing.T) {
			err := adapter.Delete(context.Background(), "", false)
			assert.EqualError(t, err, "path is required")
		})

		t.Run("should return error when context deadline exceeds", func(t *testing.T) {
			key := setupTestFileForGCSAdapter(t, adapter, nil)
			ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
			defer cancel()

			assert.ErrorIs(t, adapter.Delete(ctx, key, false), context.DeadlineExceeded)
		})

		t.Run("should return error for non existing file", func(t *testing.T) {
			assert.ErrorIs(t, adapter.Delete(context.Background(), randomKey(), false), storage.ErrObjectNotExist)
		})

		t.Run("should return error when generation parsing is failed", func(t *testing.T) {
			err := adapter.Delete(context.Background(), randomKey()+"?"+adapters.VersionIdKey+"=hello", false)
			numErr := new(strconv.NumError)
			assert.ErrorAs(t, err, &numErr)
		})

		t.Run("should return error when generation does not exist", func(t *testing.T) {
			key := setupTestFileForGCSAdapter(t, adapter, nil)

			err := adapter.Delete(context.Background(), key+"?"+adapters.VersionIdKey+"="+strconv.Itoa(rand.Int()), false)
			assert.ErrorIs(t, err, storage.ErrObjectNotExist)
		})

		t.Run("should delete the single file when recursive is unset", func(t *testing.T) {
			key := setupTestFileForGCSAdapter(t, adapter, nil)

			assert.Empty(t, adapter.Delete(context.Background(), key, false))
			exists, _ := adapter.Exists(context.Background(), key)
			assert.False(t, exists)
		})

		t.Run("should delete entire directory", func(t *testing.T) {
			baseDir := randomKey()
			keys := []string{
				baseDir + "/" + randomKey(),
				baseDir + "/" + randomKey(),
				baseDir + "/" + randomKey(),
				baseDir + "/" + randomKey(),
				baseDir + "/" + randomKey(),
			}
			for _, key := range keys {
				assert.Empty(t, adapter.Write(context.Background(), key, []byte("hello world"), nil))
			}

			assert.Empty(t, adapter.Delete(context.Background(), baseDir, true))

			for _, key := range keys {
				exists, _ := adapter.Exists(context.Background(), key)
				assert.False(t, exists)
			}
		})

		t.Run("should delete the specific version of object", func(t *testing.T) {
			key := setupTestFileForGCSAdapter(t, adapter, nil)
			_ = adapter.Write(context.Background(), key, []byte("updated"), nil)
			objGenerations, err := getTestGCSGenerations(client, key)
			if err != nil {
				t.Error(err)
				t.Fail()
				return
			}
			assert.Empty(t, adapter.Delete(context.Background(), key+"?"+adapters.VersionIdKey+"="+objGenerations[0], false))

			exists, _ := adapter.Exists(context.Background(), key+"?"+adapters.VersionIdKey+"="+objGenerations[0])
			assert.False(t, exists)
			exists, _ = adapter.Exists(context.Background(), key+"?"+adapters.VersionIdKey+"="+objGenerations[1])
			assert.True(t, exists)
		})
	})

	t.Run("Copy", func(t *testing.T) {
		t.Run("should return error when context deadline exceeds", func(t *testing.T) {
			key := setupTestFileForGCSAdapter(t, adapter, nil)
			ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
			defer cancel()

			assert.ErrorIs(t, adapter.Copy(ctx, key, randomKey()), context.DeadlineExceeded)
		})

		t.Run("should return error for non existing file", func(t *testing.T) {
			assert.ErrorIs(t, adapter.Copy(context.Background(), randomKey(), randomKey()), storage.ErrObjectNotExist)
		})

		t.Run("should not return error for valid parameters", func(t *testing.T) {
			key := setupTestFileForGCSAdapter(t, adapter, nil)
			newKey := randomKey()

			exists, _ := adapter.Exists(context.Background(), key)
			assert.True(t, exists)
			exists, _ = adapter.Exists(context.Background(), newKey)
			assert.False(t, exists)
			assert.Empty(t, adapter.Copy(context.Background(), key, newKey))
			exists, _ = adapter.Exists(context.Background(), key)
			assert.True(t, exists)
			exists, _ = adapter.Exists(context.Background(), newKey)
			assert.True(t, exists)
		})
	})

	t.Run("ComputeChecksum", func(t *testing.T) {
		t.Run("should return error when path is invalid url", func(t *testing.T) {
			cs, err := adapter.ComputeChecksum(context.Background(), "http://test:abc{DEf1=ghi@localhost:21/dir", nil)
			assert.Empty(t, cs)
			urlErr := new(url.Error)
			assert.ErrorAs(t, err, &urlErr)
			assert.Equal(t, "parse", urlErr.Op)
			assert.EqualError(t, urlErr.Err, "net/url: invalid userinfo")
		})

		t.Run("should return error when path is empty", func(t *testing.T) {
			cs, err := adapter.ComputeChecksum(context.Background(), "", nil)
			assert.Empty(t, cs)
			assert.EqualError(t, err, "path is required")
		})

		t.Run("should return error when context deadline exceeds", func(t *testing.T) {
			key := setupTestFileForGCSAdapter(t, adapter, nil)
			ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
			defer cancel()

			cs, err := adapter.ComputeChecksum(ctx, key, md5.New())
			assert.Empty(t, cs)
			assert.ErrorIs(t, err, context.DeadlineExceeded)
		})

		t.Run("should return error for non existing file", func(t *testing.T) {
			cs, err := adapter.ComputeChecksum(context.Background(), randomKey(), nil)
			assert.Empty(t, cs)
			assert.ErrorIs(t, err, storage.ErrObjectNotExist)
		})

		t.Run("should use md5 hasher if nil is passed", func(t *testing.T) {
			path := setupTestFileForGCSAdapter(t, adapter, nil)
			md5Hasher := md5.New()
			md5Hasher.Write([]byte("hello world"))
			expectedDigest := hex.EncodeToString(md5Hasher.Sum(nil))

			cs, err := adapter.ComputeChecksum(context.Background(), path, nil)
			assert.Equal(t, expectedDigest, cs)
			assert.Empty(t, err)
		})

		t.Run("should use the provided hasher and return hex digest", func(t *testing.T) {
			path := setupTestFileForGCSAdapter(t, adapter, nil)
			hashers := map[string]hash.Hash{
				"md5":    md5.New(),
				"sha1":   sha1.New(),
				"sha256": sha256.New(),
			}

			for name, hasher := range hashers {
				hasher.Write([]byte("hello world"))
				expectedDigest := hex.EncodeToString(hasher.Sum(nil))
				hasher.Reset()

				cs, err := adapter.ComputeChecksum(context.Background(), path, hasher)
				assert.Equal(t, expectedDigest, cs, fmt.Sprintf("failed to match %s digest", name))
				assert.Empty(t, err, fmt.Sprintf("failed to get empty error for %s hasher", name))
			}
		})

		t.Run("should use latest version if version id is not specified", func(t *testing.T) {
			key := setupTestFileForGCSAdapter(t, adapter, nil)
			_ = adapter.Write(context.Background(), key, []byte("updated"), nil)
			md5Hasher := md5.New()
			md5Hasher.Write([]byte("updated"))
			expectedDigest := hex.EncodeToString(md5Hasher.Sum(nil))

			cs, err := adapter.ComputeChecksum(context.Background(), key, nil)
			assert.Empty(t, err)
			assert.Equal(t, expectedDigest, cs)
		})

		t.Run("should return error when failed to parse version id", func(t *testing.T) {
			cs, err := adapter.ComputeChecksum(context.Background(), randomKey()+"?"+adapters.VersionIdKey+"=hello", nil)
			assert.Empty(t, cs)
			strErr := new(strconv.NumError)
			assert.ErrorAs(t, err, &strErr)
		})

		t.Run("should return error when version id is invalid", func(t *testing.T) {
			key := setupTestFileForGCSAdapter(t, adapter, nil)
			cs, err := adapter.ComputeChecksum(context.Background(), key+"?"+adapters.VersionIdKey+"="+strconv.Itoa(rand.Int()), nil)
			assert.Empty(t, cs)
			assert.ErrorIs(t, err, storage.ErrObjectNotExist)
		})

		t.Run("should return checksum of specified version id", func(t *testing.T) {
			key := setupTestFileForGCSAdapter(t, adapter, nil)
			_ = adapter.Write(context.Background(), key, []byte("updated"), nil)
			md5Hasher := md5.New()
			md5Hasher.Write([]byte("hello world"))
			expectedDigest := hex.EncodeToString(md5Hasher.Sum(nil))
			objGenerations, err := getTestGCSGenerations(client, key)
			if err != nil {
				t.Error(err)
				t.FailNow()
			}
			oldestVersionId := objGenerations[len(objGenerations)-1]

			cs, err := adapter.ComputeChecksum(context.Background(), key+"?"+adapters.VersionIdKey+"="+oldestVersionId, nil)
			assert.Empty(t, err)
			assert.Equal(t, expectedDigest, cs)
		})
	})

}
