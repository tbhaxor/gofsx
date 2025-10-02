package adapters_test

import (
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"math"
	"math/rand"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/stretchr/testify/assert"
	"gitlab.com/tbhaxor/gofsx/adapters"

	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
)

var awsTestBucket = aws.String("gofsx-testing")

func randomKey() string {
	charset := "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	b := make([]byte, 7)
	for i := range b {
		b[i] = charset[rand.Intn(len(charset))]
	}
	return string(b)
}

func setupS3FileForTest(t *testing.T, adapter adapters.S3Adapter, config *adapters.S3WriteConfig) (string, string) {
	key := randomKey()
	err := adapter.Write(context.Background(), key, []byte("hello world"), config)
	assert.Empty(t, err)
	t.Cleanup(func() {
		_ = adapter.Delete(context.Background(), key, false)
	})
	objVersionResponse, _ := adapter.GetClient().ListObjectVersions(context.Background(), &s3.ListObjectVersionsInput{
		Bucket: awsTestBucket,
		Prefix: aws.String(key),
	})
	return key, aws.ToString(objVersionResponse.Versions[0].VersionId)
}

func TestS3Adapter(t *testing.T) {
	cfg, _ := config.LoadDefaultConfig(context.Background())
	adapter, _ := adapters.NewS3Adapter(context.Background(), cfg, aws.ToString(awsTestBucket), nil)

	t.Run("should return error when context deadline exceeds", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
		defer cancel()

		adapter, err := adapters.NewS3Adapter(ctx, cfg, *awsTestBucket, nil)
		assert.Empty(t, adapter)
		assert.ErrorIs(t, context.DeadlineExceeded, err)
	})

	t.Run("should return error when bucket is not found", func(t *testing.T) {
		adapter, err := adapters.NewS3Adapter(context.Background(), cfg, "some random storage bucket", nil)
		assert.Empty(t, adapter)
		var apiErr *awshttp.ResponseError
		assert.ErrorAs(t, err, &apiErr)
		assert.Equal(t, http.StatusBadRequest, apiErr.Response.StatusCode)
	})

	t.Run("should use default visibility when nil is provided", func(t *testing.T) {
		keys := []string{
			randomKey(),
			randomKey(),
		}
		_ = adapter.Write(context.Background(), keys[0], []byte("hello world"), &adapters.S3WriteConfig{Visibility: adapters.VisibilityPublic})
		_ = adapter.Write(context.Background(), keys[1], []byte("hello world"), &adapters.S3WriteConfig{Visibility: adapters.VisibilityPrivate})
		t.Cleanup(func() {
			_ = adapter.Delete(context.Background(), keys[0], false)
			_ = adapter.Delete(context.Background(), keys[1], false)
		})

		obj1AclResp, _ := adapter.GetClient().GetObjectAcl(context.Background(), &s3.GetObjectAclInput{
			Bucket: awsTestBucket,
			Key:    aws.String(keys[0]),
		})
		assert.Len(t, obj1AclResp.Grants, 2)
		for _, grant := range obj1AclResp.Grants {
			switch grant.Permission {
			case types.PermissionFullControl:
				assert.Equal(t, types.TypeCanonicalUser, grant.Grantee.Type)
				assert.Empty(t, grant.Grantee.URI)
			case types.PermissionRead:
				assert.Equal(t, types.TypeGroup, grant.Grantee.Type)
				assert.NotEmpty(t, grant.Grantee.URI)
				assert.Regexp(t, `AllUsers$`, aws.ToString(grant.Grantee.URI))
			default:
				t.Fatalf("unexpected grant permission: %v", grant.Permission)
			}
		}
		obj2AclResp, _ := adapter.GetClient().GetObjectAcl(context.Background(), &s3.GetObjectAclInput{
			Bucket: awsTestBucket,
			Key:    aws.String(keys[1]),
		})
		assert.Len(t, obj2AclResp.Grants, 1)
		assert.Equal(t, types.PermissionFullControl, obj2AclResp.Grants[0].Permission)
		assert.Equal(t, types.TypeCanonicalUser, obj2AclResp.Grants[0].Grantee.Type)
	})

	t.Run("should use visibility mapping provided in contructor", func(t *testing.T) {
		adapter, _ := adapters.NewS3Adapter(context.Background(), cfg, *awsTestBucket, map[adapters.VisibilityMode]types.ObjectCannedACL{adapters.VisibilityPublic: types.ObjectCannedACLPublicReadWrite})
		key := randomKey()
		_ = adapter.Write(context.Background(), key, []byte("hello world"), &adapters.S3WriteConfig{Visibility: adapters.VisibilityPublic})
		t.Cleanup(func() {
			_ = adapter.Delete(context.Background(), key, false)
		})

		objAcl, _ := adapter.GetClient().GetObjectAcl(context.Background(), &s3.GetObjectAclInput{
			Bucket: awsTestBucket,
			Key:    aws.String(key),
		})
		assert.Len(t, objAcl.Grants, 3)
		for _, grant := range objAcl.Grants {
			switch grant.Permission {
			case types.PermissionRead:
				assert.Equal(t, types.TypeGroup, grant.Grantee.Type)
				assert.NotEmpty(t, grant.Grantee.URI)
				assert.Regexp(t, `AllUsers$`, aws.ToString(grant.Grantee.URI))
			case types.PermissionWrite:
				assert.Equal(t, types.TypeGroup, grant.Grantee.Type)
				assert.NotEmpty(t, grant.Grantee.URI)
				assert.Regexp(t, `AllUsers$`, aws.ToString(grant.Grantee.URI))
			case types.PermissionFullControl:
				assert.Equal(t, types.TypeCanonicalUser, grant.Grantee.Type)
				assert.Empty(t, grant.Grantee.URI)
			default:
				t.Fatalf("unexpected grant permission: %v", grant.Permission)
			}
		}
	})

	t.Run("GetClient", func(t *testing.T) {
		t.Run("should return not nil s3 client", func(t *testing.T) {
			var client any = adapter.GetClient()
			assert.NotEmpty(t, client)
			_, ok := client.(*s3.Client)
			assert.True(t, ok)
		})
	})

	t.Run("Exists", func(t *testing.T) {
		key, versionId := setupS3FileForTest(t, adapter, nil)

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
			assert.NotEmpty(t, err)
		})

		t.Run("should return error when exceeds context deadline", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
			defer cancel()

			exists, err := adapter.Exists(ctx, key)
			assert.False(t, exists)
			assert.ErrorIs(t, context.DeadlineExceeded, err)
		})

		t.Run("should return false for non existing key", func(t *testing.T) {
			exists, err := adapter.Exists(context.Background(), randomKey())
			assert.Empty(t, err)
			assert.False(t, exists)
		})

		t.Run("should return error for malformed version id", func(t *testing.T) {
			exists, err := adapter.Exists(context.Background(), key+"?"+adapters.VersionIdKey+"="+randomKey())
			assert.False(t, exists)
			assert.NotEmpty(t, err)
			var re *awshttp.ResponseError
			assert.ErrorAs(t, err, &re)
			assert.Equal(t, http.StatusBadRequest, re.Response.StatusCode)
		})

		t.Run("should return false for invalid version id of existing key", func(t *testing.T) {
			_, incorrectVersionId := setupS3FileForTest(t, adapter, nil)

			exists, err := adapter.Exists(context.Background(), key+"?"+adapters.VersionIdKey+"="+incorrectVersionId)
			assert.Empty(t, err)
			assert.False(t, exists)
		})

		t.Run("should return true for exisiting object without providing version id", func(t *testing.T) {
			exists, err := adapter.Exists(context.Background(), key)
			assert.Empty(t, err)
			assert.True(t, exists)
		})

		t.Run("should return true for matching pair of key and version id", func(t *testing.T) {
			exists, err := adapter.Exists(context.Background(), key+"?"+adapters.VersionIdKey+"="+versionId)
			assert.Empty(t, err)
			assert.True(t, exists)
		})
	})

	t.Run("SetVisibility", func(t *testing.T) {
		key, versionId := setupS3FileForTest(t, adapter, nil)

		t.Run("should return error when path is invalid url", func(t *testing.T) {
			err := adapter.SetVisibility(context.Background(), "http://test:abc{DEf1=ghi@localhost:21/dir", adapters.VisibilityPrivate)
			urlErr := new(url.Error)
			assert.ErrorAs(t, err, &urlErr)
			assert.Equal(t, "parse", urlErr.Op)
			assert.EqualError(t, urlErr.Err, "net/url: invalid userinfo")
		})

		t.Run("should return error when path is empty", func(t *testing.T) {
			assert.NotEmpty(t, adapter.SetVisibility(context.Background(), "", adapters.VisibilityPrivate))
		})

		t.Run("should return error when exceeds context deadline", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
			defer cancel()

			assert.ErrorIs(t, adapter.SetVisibility(ctx, key, adapters.VisibilityPrivate), context.DeadlineExceeded)
		})

		t.Run("should return error for non existing key", func(t *testing.T) {
			err := adapter.SetVisibility(context.Background(), randomKey(), adapters.VisibilityPrivate)
			assert.NotEmpty(t, err)
			var re *awshttp.ResponseError
			assert.ErrorAs(t, err, &re)
			assert.Equal(t, http.StatusNotFound, re.Response.StatusCode)
		})

		t.Run("should return error when version id is malformed", func(t *testing.T) {
			err := adapter.SetVisibility(context.Background(), key+"?"+adapters.VersionIdKey+"="+randomKey(), adapters.VisibilityPrivate)
			assert.NotEmpty(t, err)
			var re *awshttp.ResponseError
			assert.ErrorAs(t, err, &re)
			assert.Equal(t, http.StatusBadRequest, re.Response.StatusCode)
		})

		t.Run("should return error when invalid visibility mode is provided", func(t *testing.T) {
			assert.NotEmpty(t, adapter.SetVisibility(context.Background(), key, adapters.VisibilityMode(randomKey())))
		})

		t.Run("should return error for invalid version id of existing key", func(t *testing.T) {
			_, incorrectVersionId := setupS3FileForTest(t, adapter, nil)

			err := adapter.SetVisibility(context.Background(), key+"?"+adapters.VersionIdKey+"="+incorrectVersionId, adapters.VisibilityPrivate)
			assert.NotEmpty(t, err)
			var re *awshttp.ResponseError
			assert.ErrorAs(t, err, &re)
			assert.Equal(t, http.StatusNotFound, re.Response.StatusCode)
		})

		t.Run("should update object visibility for existing key without providing version id", func(t *testing.T) {
			assert.Empty(t, adapter.SetVisibility(context.Background(), key, adapters.VisibilityPrivate))
			vis, _ := adapter.Visibility(context.Background(), key)
			assert.Equal(t, adapters.VisibilityPrivate, vis)
		})

		t.Run("should update visibility when correct version id is provided", func(t *testing.T) {
			oldVis, _ := adapter.Visibility(context.Background(), key+"?"+adapters.VersionIdKey+"="+versionId)
			assert.Empty(t, adapter.SetVisibility(context.Background(), key, adapters.VisibilityPublic))
			newVis, _ := adapter.Visibility(context.Background(), key)
			assert.NotEqual(t, newVis, oldVis)
		})

		t.Run("should return error when visibility mode is invalid", func(t *testing.T) {
			err := adapter.SetVisibility(context.Background(), randomKey(), adapters.VisibilityMode(randomKey()))
			assert.ErrorIs(t, err, adapters.ErrInvalidVisibilityMode)
		})
	})

	t.Run("Visibility", func(t *testing.T) {
		key, _ := setupS3FileForTest(t, adapter, nil)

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
			assert.NotEmpty(t, err)
		})

		t.Run("should return error when exceeds context deadline", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
			defer cancel()

			vis, err := adapter.Visibility(ctx, key)
			assert.ErrorIs(t, context.DeadlineExceeded, err)
			assert.Empty(t, vis)
		})

		t.Run("should return error for non existing key", func(t *testing.T) {
			vis, err := adapter.Visibility(context.Background(), randomKey())
			assert.NotEmpty(t, err)
			assert.Empty(t, vis)
			var re *awshttp.ResponseError
			assert.ErrorAs(t, err, &re)
			assert.Equal(t, http.StatusNotFound, re.Response.StatusCode)
		})

		t.Run("should return error when version id is malformed", func(t *testing.T) {
			vis, err := adapter.Visibility(context.Background(), key+"?"+adapters.VersionIdKey+"="+randomKey())
			assert.NotEmpty(t, err)
			assert.Empty(t, vis)
			var re *awshttp.ResponseError
			assert.ErrorAs(t, err, &re)
			assert.Equal(t, http.StatusBadRequest, re.Response.StatusCode)
		})

		t.Run("should return error for invalid version id of existing key", func(t *testing.T) {
			_, incorrectVersionId := setupS3FileForTest(t, adapter, nil)

			vis, err := adapter.Visibility(context.Background(), key+"?"+adapters.VersionIdKey+"="+incorrectVersionId)
			assert.NotEmpty(t, err)
			assert.Empty(t, vis)
			var re *awshttp.ResponseError
			assert.ErrorAs(t, err, &re)
			assert.Equal(t, http.StatusNotFound, re.Response.StatusCode)
		})

		t.Run("should return visibility of existing object without providing version id", func(t *testing.T) {
			pubKey, _ := setupS3FileForTest(t, adapter, &adapters.S3WriteConfig{
				Visibility: adapters.VisibilityPublic,
			})
			privKey, _ := setupS3FileForTest(t, adapter, &adapters.S3WriteConfig{
				Visibility: adapters.VisibilityPrivate,
			})

			vis, err := adapter.Visibility(context.Background(), pubKey)
			assert.Empty(t, err)
			assert.Equal(t, adapters.VisibilityPublic, vis)

			vis, err = adapter.Visibility(context.Background(), privKey)
			assert.Empty(t, err)
			assert.Equal(t, adapters.VisibilityPrivate, vis)
		})

		t.Run("should return visibility of existing object with matching version id", func(t *testing.T) {
			pubKey, pubVersionId := setupS3FileForTest(t, adapter, &adapters.S3WriteConfig{
				Visibility: adapters.VisibilityPublic,
			})
			privKey, privVersionId := setupS3FileForTest(t, adapter, &adapters.S3WriteConfig{
				Visibility: adapters.VisibilityPrivate,
			})

			vis, err := adapter.Visibility(context.Background(), pubKey+"?"+adapters.VersionIdKey+"="+pubVersionId)
			assert.Empty(t, err)
			assert.Equal(t, adapters.VisibilityPublic, vis)

			vis, err = adapter.Visibility(context.Background(), privKey+"?"+adapters.VersionIdKey+"="+privVersionId)
			assert.Empty(t, err)
			assert.Equal(t, adapters.VisibilityPrivate, vis)
		})
	})

	t.Run("ComputeChecksum", func(t *testing.T) {
		key, versionId := setupS3FileForTest(t, adapter, nil)

		t.Run("should return error when path is invalid url", func(t *testing.T) {
			cs, err := adapter.ComputeChecksum(context.Background(), "http://test:abc{DEf1=ghi@localhost:21/dir", nil)
			assert.Empty(t, cs)
			urlErr := new(url.Error)
			assert.ErrorAs(t, err, &urlErr)
			assert.Equal(t, "parse", urlErr.Op)
			assert.EqualError(t, urlErr.Err, "net/url: invalid userinfo")
		})

		t.Run("should return error when path is empty", func(t *testing.T) {
			cs, err := adapter.ComputeChecksum(context.Background(), "", md5.New())
			assert.Empty(t, cs)
			assert.NotEmpty(t, err)
		})

		t.Run("should return error when exceeds context deadline", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
			defer cancel()

			cs, err := adapter.ComputeChecksum(ctx, key, sha1.New())
			assert.Empty(t, cs)
			assert.ErrorIs(t, context.DeadlineExceeded, err)
		})

		t.Run("should return error for non existing key", func(t *testing.T) {
			cs, err := adapter.ComputeChecksum(context.Background(), randomKey(), sha1.New())
			assert.Empty(t, cs)
			assert.NotEmpty(t, err)
			var re *awshttp.ResponseError
			assert.ErrorAs(t, err, &re)
			assert.Equal(t, http.StatusNotFound, re.Response.StatusCode)
		})

		t.Run("should return error when version id is malformed", func(t *testing.T) {
			cs, err := adapter.ComputeChecksum(context.Background(), key+"?"+adapters.VersionIdKey+"="+randomKey(), sha1.New())
			assert.Empty(t, cs)
			assert.NotEmpty(t, err)
			var re *awshttp.ResponseError
			assert.ErrorAs(t, err, &re)
			assert.Equal(t, http.StatusBadRequest, re.Response.StatusCode)
		})

		t.Run("should return error for invalid version id of existing key", func(t *testing.T) {
			_, incorrectVersionId := setupS3FileForTest(t, adapter, nil)

			cs, err := adapter.ComputeChecksum(context.Background(), key+"?"+adapters.VersionIdKey+"="+incorrectVersionId, sha1.New())
			assert.Empty(t, cs)
			assert.NotEmpty(t, err)
			var re *awshttp.ResponseError
			assert.ErrorAs(t, err, &re)
			assert.Equal(t, http.StatusNotFound, re.Response.StatusCode)
		})

		t.Run("should compute checksum for using provided hasher for existing object without providing version id", func(t *testing.T) {
			hashers := map[string]hash.Hash{
				"sha1":   sha1.New(),
				"sha256": sha256.New(),
				"md5":    md5.New(),
			}

			for name, hasher := range hashers {
				hasher.Write([]byte("hello world"))
				digest := hex.EncodeToString(hasher.Sum(nil))
				hasher.Reset()

				checksum, err := adapter.ComputeChecksum(context.Background(), key, hasher)
				assert.Empty(t, err)
				assert.Equal(t, digest, checksum, fmt.Sprintf("failed for %s hasher", name))
			}

		})

		t.Run("should compute checksum for using provided hasher for existing object with version id", func(t *testing.T) {
			hashers := map[string]hash.Hash{
				"sha1":   sha1.New(),
				"sha256": sha256.New(),
				"md5":    md5.New(),
			}

			for name, hasher := range hashers {
				hasher.Write([]byte("hello world"))
				digest := hex.EncodeToString(hasher.Sum(nil))
				hasher.Reset()

				checksum, err := adapter.ComputeChecksum(context.Background(), key+"?"+adapters.VersionIdKey+"="+versionId, hasher)
				assert.Empty(t, err)
				assert.Equal(t, digest, checksum, fmt.Sprintf("failed for %s hasher", name))
			}
		})

		t.Run("should return error when io copy fails", func(t *testing.T) {
			cs, err := adapter.ComputeChecksum(context.Background(), key, errHasher{})
			assert.Empty(t, cs)
			assert.EqualError(t, err, "hash write error")
		})
	})

	t.Run("Move", func(t *testing.T) {
		key, _ := setupS3FileForTest(t, adapter, nil)

		t.Run("should return error when path is invalid url", func(t *testing.T) {
			err := adapter.Move(context.Background(), "http://test:abc{DEf1=ghi@localhost:21/dir", randomKey())
			urlErr := new(url.Error)
			assert.ErrorAs(t, err, &urlErr)
			assert.Equal(t, "parse", urlErr.Op)
			assert.EqualError(t, urlErr.Err, "net/url: invalid userinfo")

			err = adapter.Move(context.Background(), randomKey(), "http://test:abc{DEf1=ghi@localhost:21/dir")
			assert.ErrorAs(t, err, &urlErr)
			assert.Equal(t, "parse", urlErr.Op)
			assert.EqualError(t, urlErr.Err, "net/url: invalid userinfo")
		})

		t.Run("should return error when paths are empty", func(t *testing.T) {
			assert.NotEmpty(t, adapter.Move(context.Background(), "", key))
			assert.NotEmpty(t, adapter.Move(context.Background(), key, ""))
		})

		t.Run("should return error when exceeds context deadline", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
			defer cancel()

			assert.ErrorIs(t, context.DeadlineExceeded, adapter.Move(ctx, key, randomKey()))
		})

		t.Run("should return error when sourcePath and destPath are same", func(t *testing.T) {
			assert.NotEmpty(t, adapter.Move(context.Background(), key, key))
			assert.NotEmpty(t, adapter.Move(context.Background(), key+"?"+adapters.VersionIdKey+"=1000", key+"?"+adapters.VersionIdKey+"=2000"))
		})

		t.Run("should return error when sourcePath does not exist", func(t *testing.T) {
			err := adapter.Move(context.Background(), randomKey(), randomKey())
			assert.NotEmpty(t, err)
			var re *awshttp.ResponseError
			assert.ErrorAs(t, err, &re)
			assert.Equal(t, http.StatusNotFound, re.Response.StatusCode)
		})

		t.Run("should move the object and return false for old key", func(t *testing.T) {
			newName := randomKey()

			assert.Empty(t, adapter.Move(context.Background(), key, newName))
			exists, _ := adapter.Exists(context.Background(), key)
			assert.False(t, exists)
			exists, _ = adapter.Exists(context.Background(), newName)
			assert.True(t, exists)
		})
	})

	t.Run("Copy", func(t *testing.T) {
		key, _ := setupS3FileForTest(t, adapter, nil)

		t.Run("should return error when path is invalid url", func(t *testing.T) {
			err := adapter.Copy(context.Background(), "http://test:abc{DEf1=ghi@localhost:21/dir", randomKey())
			urlErr := new(url.Error)
			assert.ErrorAs(t, err, &urlErr)
			assert.Equal(t, "parse", urlErr.Op)
			assert.EqualError(t, urlErr.Err, "net/url: invalid userinfo")

			err = adapter.Copy(context.Background(), randomKey(), "http://test:abc{DEf1=ghi@localhost:21/dir")
			assert.ErrorAs(t, err, &urlErr)
			assert.Equal(t, "parse", urlErr.Op)
			assert.EqualError(t, urlErr.Err, "net/url: invalid userinfo")
		})

		t.Run("should return error when path is empty", func(t *testing.T) {
			assert.NotEmpty(t, adapter.Copy(context.Background(), "", key))
			assert.NotEmpty(t, adapter.Copy(context.Background(), key, ""))
		})

		t.Run("should return error when exceeds context deadline", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
			defer cancel()

			assert.ErrorIs(t, context.DeadlineExceeded, adapter.Copy(ctx, key, randomKey()))
		})

		t.Run("should return error for non existing key", func(t *testing.T) {
			err := adapter.Copy(context.Background(), randomKey(), randomKey())
			assert.NotEmpty(t, err)
			var re *awshttp.ResponseError
			assert.ErrorAs(t, err, &re)
			assert.Equal(t, http.StatusNotFound, re.Response.StatusCode)
		})

		t.Run("should return error when sourcePath and destPath are same", func(t *testing.T) {
			assert.NotEmpty(t, adapter.Copy(context.Background(), key, key))
			assert.NotEmpty(t, adapter.Copy(context.Background(), key+"?"+adapters.VersionIdKey+"=1000", key+"?"+adapters.VersionIdKey+"=2000"))
		})

		t.Run("should return error when sourcePath does not exist", func(t *testing.T) {
			err := adapter.Copy(context.Background(), randomKey(), randomKey())
			assert.NotEmpty(t, err)
			var re *awshttp.ResponseError
			assert.ErrorAs(t, err, &re)
			assert.Equal(t, http.StatusNotFound, re.Response.StatusCode)
		})

		t.Run("should not return any error on valid input", func(t *testing.T) {
			newKey := randomKey()
			t.Cleanup(func() {
				_ = adapter.Delete(context.Background(), newKey, false)
			})

			err := adapter.Copy(context.Background(), key, newKey)
			assert.Empty(t, err)
			exists, _ := adapter.Exists(context.Background(), key)
			assert.True(t, exists)
			exists, _ = adapter.Exists(context.Background(), newKey)
			assert.True(t, exists)
		})
	})

	t.Run("GetTemporaryUrl", func(t *testing.T) {
		t.Run("should always return error", func(t *testing.T) {
			tmpUrl, httpHeaders, err := adapter.GetTemporaryUrl(context.Background(), randomKey(), nil)
			assert.Empty(t, tmpUrl)
			assert.Empty(t, httpHeaders)
			assert.EqualError(t, err, "use GetPublicUrl instead")
		})
	})

	t.Run("GetPublicUrl", func(t *testing.T) {
		key, versionId := setupS3FileForTest(t, adapter, &adapters.S3WriteConfig{
			Visibility: adapters.VisibilityPrivate,
		})

		t.Run("should return error when path is invalid url", func(t *testing.T) {
			pubUrl, headers, err := adapter.GetPublicUrl(context.Background(), "http://test:abc{DEf1=ghi@localhost:21/dir", adapters.S3PublicUrlConfig{})
			assert.Empty(t, pubUrl)
			assert.Empty(t, headers)
			urlErr := new(url.Error)
			assert.ErrorAs(t, err, &urlErr)
			assert.Equal(t, "parse", urlErr.Op)
			assert.EqualError(t, urlErr.Err, "net/url: invalid userinfo")
		})

		t.Run("should return error for invalid method", func(t *testing.T) {
			pubUrl, httpHeaders, err := adapter.GetPublicUrl(context.Background(), key, adapters.S3PublicUrlConfig{
				Method: http.MethodPost,
			})
			assert.Empty(t, pubUrl)
			assert.Empty(t, httpHeaders)
			assert.EqualError(t, err, "method POST not supported")
		})

		t.Run("should accept version id in the GET method", func(t *testing.T) {
			pubUrl, httpHeaders, err := adapter.GetPublicUrl(context.Background(), key+"?"+adapters.VersionIdKey+"="+versionId, adapters.S3PublicUrlConfig{
				Method: http.MethodGet,
			})
			assert.NotEmpty(t, httpHeaders)
			assert.Empty(t, err)
			assert.Equal(t, versionId, pubUrl.Query().Get("versionId"))

			pubUrl, httpHeaders, err = adapter.GetPublicUrl(context.Background(), key+"?"+adapters.VersionIdKey+"="+versionId, adapters.S3PublicUrlConfig{
				Method: http.MethodPut,
			})
			assert.NotEmpty(t, httpHeaders)
			assert.Empty(t, err)
			assert.False(t, pubUrl.Query().Has("versionId"))
		})

		t.Run("should return GET presigned url for existing", func(t *testing.T) {
			pubUrl, httpHeaders, err := adapter.GetPublicUrl(context.Background(), key, adapters.S3PublicUrlConfig{
				Method: http.MethodGet,
			})
			assert.Empty(t, err)
			assert.NotEmpty(t, httpHeaders)
			assert.Equal(t, fmt.Sprintf("%s.s3.%s.amazonaws.com", *awsTestBucket, cfg.Region), pubUrl.Hostname())
			awsCreds, _ := cfg.Credentials.Retrieve(context.Background())
			assert.Equal(t, key, pubUrl.Path[1:])
			assert.Equal(t, "900", pubUrl.Query().Get("X-Amz-Expires"))
			assert.Equal(t, "AWS4-HMAC-SHA256", pubUrl.Query().Get("X-Amz-Algorithm"))
			assert.Equal(t, "ENABLED", pubUrl.Query().Get("X-Amz-Checksum-Mode"))
			assert.Equal(t, "GetObject", pubUrl.Query().Get("x-id"))
			assert.Regexp(t, "^"+awsCreds.AccessKeyID+"/\\d+/"+cfg.Region, pubUrl.Query().Get("X-Amz-Credential"))
		})

		t.Run("should accept custom expiry time works with any method", func(t *testing.T) {
			pubUrl, httpHeaders, err := adapter.GetPublicUrl(context.Background(), key, adapters.S3PublicUrlConfig{
				Method: http.MethodGet,
				Expiry: aws.Time(time.Now().Add(20 * time.Minute)),
			})
			assert.NotEmpty(t, httpHeaders)
			assert.Empty(t, err)
			assert.Equal(t, strconv.Itoa(20*60-1), pubUrl.Query().Get("X-Amz-Expires"))
		})

		t.Run("should not accept expiry if its in the past", func(t *testing.T) {
			pubUrl, httpHeaders, err := adapter.GetPublicUrl(context.Background(), key, adapters.S3PublicUrlConfig{
				Method: http.MethodGet,
				Expiry: aws.Time(time.Now().Add(-20 * time.Minute)),
			})
			assert.Empty(t, err)
			assert.NotEmpty(t, httpHeaders)
			assert.Empty(t, err)
			assert.Equal(t, "900", pubUrl.Query().Get("X-Amz-Expires"))
		})

		t.Run("should return PUT presigned url for existing", func(t *testing.T) {
			key := randomKey()
			pubUrl, httpHeaders, err := adapter.GetPublicUrl(context.Background(), key, adapters.S3PublicUrlConfig{
				Method: http.MethodPut,
			})
			assert.NotEmpty(t, httpHeaders)
			assert.Empty(t, err)
			assert.Equal(t, fmt.Sprintf("%s.s3.%s.amazonaws.com", *awsTestBucket, cfg.Region), pubUrl.Hostname())
			awsCredentials, _ := cfg.Credentials.Retrieve(context.Background())
			assert.Equal(t, key, pubUrl.Path[1:])
			assert.Equal(t, "900", pubUrl.Query().Get("X-Amz-Expires"))
			assert.Equal(t, "AWS4-HMAC-SHA256", pubUrl.Query().Get("X-Amz-Algorithm"))
			assert.False(t, pubUrl.Query().Has("X-Amz-Checksum-Mode"))
			assert.Equal(t, "PutObject", pubUrl.Query().Get("x-id"))
			assert.Regexp(t, "^"+awsCredentials.AccessKeyID+"/\\d+/"+cfg.Region, pubUrl.Query().Get("X-Amz-Credential"))
		})
	})

	t.Run("Write", func(t *testing.T) {
		t.Run("should return error when path is invalid url", func(t *testing.T) {
			err := adapter.Write(context.Background(), "http://test:abc{DEf1=ghi@localhost:21/dir", []byte("hello world"), nil)
			urlErr := new(url.Error)
			assert.ErrorAs(t, err, &urlErr)
			assert.Equal(t, "parse", urlErr.Op)
			assert.EqualError(t, urlErr.Err, "net/url: invalid userinfo")
		})

		t.Run("should return error when path is empty", func(t *testing.T) {
			assert.NotEmpty(t, adapter.Write(context.Background(), "", []byte{}, nil))
		})

		t.Run("should return error when exceeds context deadline", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
			defer cancel()

			assert.ErrorIs(t, context.DeadlineExceeded, adapter.Write(ctx, randomKey(), []byte{}, nil))
		})

		t.Run("should use default values of config when nil or empty config is passed", func(t *testing.T) {
			keys := []string{
				randomKey(),
				randomKey(),
			}
			t.Cleanup(func() {
				_ = adapter.Delete(context.Background(), keys[0], false)
				_ = adapter.Delete(context.Background(), keys[1], false)
			})

			assert.Empty(t, adapter.Write(context.Background(), keys[0], []byte("hello world"), nil))
			vis, _ := adapter.Visibility(context.Background(), keys[0])
			assert.Equal(t, adapters.VisibilityPublic, vis)
			mimeType, _ := adapter.MimeType(context.Background(), keys[0])
			assert.Regexp(t, `^text/plain`, mimeType)
			headObjResp, _ := adapter.GetClient().HeadObject(context.Background(), &s3.HeadObjectInput{
				Bucket: awsTestBucket,
				Key:    aws.String(keys[0]),
			})
			assert.Empty(t, headObjResp.ObjectLockRetainUntilDate)
			assert.Empty(t, headObjResp.ObjectLockMode)

			assert.Empty(t, adapter.Write(context.Background(), keys[1], []byte("hello world"), nil))
			vis, _ = adapter.Visibility(context.Background(), keys[1])
			assert.Equal(t, adapters.VisibilityPublic, vis)
			mimeType, _ = adapter.MimeType(context.Background(), keys[1])
			assert.Regexp(t, `^text/plain`, mimeType)
			headObjResp, _ = adapter.GetClient().HeadObject(context.Background(), &s3.HeadObjectInput{
				Bucket: awsTestBucket,
				Key:    aws.String(keys[1]),
			})
			assert.Empty(t, headObjResp.ObjectLockRetainUntilDate)
			assert.Empty(t, headObjResp.ObjectLockMode)
		})

		t.Run("should use visibility provided in the config", func(t *testing.T) {
			key := randomKey()
			t.Cleanup(func() {
				_ = adapter.Delete(context.Background(), key, false)
			})

			assert.Empty(t, adapter.Write(context.Background(), key, []byte("hello world"), &adapters.S3WriteConfig{
				Visibility: adapters.VisibilityPrivate,
			}))
			vis, _ := adapter.Visibility(context.Background(), key)
			assert.Equal(t, adapters.VisibilityPrivate, vis)
		})

		t.Run("should use mime type provided in the config", func(t *testing.T) {
			key := randomKey()
			t.Cleanup(func() {
				_ = adapter.Delete(context.Background(), key, false)
			})

			assert.Empty(t, adapter.Write(context.Background(), key, []byte("hello world"), &adapters.S3WriteConfig{
				ContentType: "audio/wav",
			}))
			mimeType, _ := adapter.MimeType(context.Background(), key)
			assert.Equal(t, "audio/wav", mimeType)
		})

		t.Run("should set lock mode to empty string if retain until is nil", func(t *testing.T) {
			key := randomKey()
			t.Cleanup(func() {
				_ = adapter.Delete(context.Background(), key, false)
			})

			assert.Empty(t, adapter.Write(context.Background(), key, []byte("hello world"), &adapters.S3WriteConfig{
				RetentionLockMode: types.ObjectLockModeCompliance,
			}))
			headObjResp, _ := adapter.GetClient().HeadObject(context.Background(), &s3.HeadObjectInput{
				Bucket: awsTestBucket,
				Key:    aws.String(key),
			})
			assert.Empty(t, headObjResp.ObjectLockMode)
		})

		t.Run("should accept rentain until and set lock mode to compliance if not specified", func(t *testing.T) {
			key := randomKey()
			t.Cleanup(func() {
				_ = adapter.Delete(context.Background(), key, false)
			})
			retainUntil := time.Now().Add(24 * time.Hour)

			assert.Empty(t, adapter.Write(context.Background(), key, []byte("hello world"), &adapters.S3WriteConfig{
				RetainUntil: aws.Time(retainUntil),
			}))
			headObjResp, _ := adapter.GetClient().HeadObject(context.Background(), &s3.HeadObjectInput{
				Bucket: awsTestBucket,
				Key:    aws.String(key),
			})
			assert.NotEmpty(t, headObjResp.ObjectLockRetainUntilDate)
			assert.LessOrEqual(t, int(math.Abs(retainUntil.Sub(aws.ToTime(headObjResp.ObjectLockRetainUntilDate)).Seconds())), 3)
			assert.Equal(t, types.ObjectLockModeCompliance, headObjResp.ObjectLockMode)
		})

		t.Run("should accept lock mode if provided along with retain until", func(t *testing.T) {
			key := randomKey()
			t.Cleanup(func() {
				client := adapter.GetClient()
				paginator := s3.NewListObjectVersionsPaginator(client, &s3.ListObjectVersionsInput{
					Bucket: awsTestBucket,
					Prefix: aws.String(key),
				})
				for paginator.HasMorePages() {
					page, _ := paginator.NextPage(context.Background())
					for _, row := range page.Versions {
						_, _ = client.DeleteObject(context.Background(), &s3.DeleteObjectInput{
							Bucket:                    awsTestBucket,
							Key:                       row.Key,
							VersionId:                 row.VersionId,
							BypassGovernanceRetention: aws.Bool(true),
						})
					}
				}
			})
			retainUntil := time.Now().Add(24 * time.Hour)

			assert.Empty(t, adapter.Write(context.Background(), key, []byte("hello world"), &adapters.S3WriteConfig{
				RetainUntil:       aws.Time(retainUntil),
				RetentionLockMode: types.ObjectLockModeGovernance,
			}))
			headObjResp, _ := adapter.GetClient().HeadObject(context.Background(), &s3.HeadObjectInput{
				Bucket: awsTestBucket,
				Key:    aws.String(key),
			})
			assert.NotEmpty(t, headObjResp.ObjectLockRetainUntilDate)
			assert.LessOrEqual(t, int(math.Abs(retainUntil.Sub(aws.ToTime(headObjResp.ObjectLockRetainUntilDate)).Seconds())), 3)
			assert.Equal(t, types.ObjectLockModeGovernance, headObjResp.ObjectLockMode)
		})

		t.Run("should create new versions for existing object", func(t *testing.T) {
			key, versionId := setupS3FileForTest(t, adapter, nil)
			t.Cleanup(func() {
				_ = adapter.Delete(context.Background(), key, false)
			})

			assert.Empty(t, adapter.Write(context.Background(), key, []byte("some text"), nil))
			verRes, _ := adapter.GetClient().ListObjectVersions(context.Background(), &s3.ListObjectVersionsInput{
				Bucket: awsTestBucket,
				Prefix: aws.String(key),
			})
			assert.Len(t, verRes.Versions, 2)
			assert.NotEqual(t, versionId, *verRes.Versions[0].VersionId)
			assert.Equal(t, versionId, *verRes.Versions[1].VersionId)

			v1Content, _ := adapter.Read(context.Background(), key+"?"+adapters.VersionIdKey+"="+versionId)
			v2Content, _ := adapter.Read(context.Background(), key+"?"+adapters.VersionIdKey+"="+*verRes.Versions[0].VersionId)
			assert.Equal(t, []byte("hello world"), v1Content)
			assert.Equal(t, []byte("some text"), v2Content)
		})

		t.Run("should return error when visibility mode is invalid", func(t *testing.T) {
			err := adapter.Write(context.Background(), randomKey(), []byte("hello"), &adapters.S3WriteConfig{
				Visibility: adapters.VisibilityMode(randomKey()),
			})
			assert.ErrorIs(t, err, adapters.ErrInvalidVisibilityMode)
		})
	})

	t.Run("WriteStream", func(t *testing.T) {
		t.Run("should return error when path is invalid url", func(t *testing.T) {
			err := adapter.WriteStream(context.Background(), "http://test:abc{DEf1=ghi@localhost:21/dir", strings.NewReader("hello world"), nil)
			urlErr := new(url.Error)
			assert.ErrorAs(t, err, &urlErr)
			assert.Equal(t, "parse", urlErr.Op)
			assert.EqualError(t, urlErr.Err, "net/url: invalid userinfo")
		})

		t.Run("should return error when path is empty", func(t *testing.T) {
			assert.NotEmpty(t, adapter.WriteStream(context.Background(), "", strings.NewReader(""), nil))
		})

		t.Run("should return error when exceeds context deadline", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
			defer cancel()

			assert.ErrorIs(t, context.DeadlineExceeded, adapter.WriteStream(ctx, randomKey(), strings.NewReader(""), nil))
		})

		t.Run("should use default config if passed nil", func(t *testing.T) {
			key := randomKey()
			t.Cleanup(func() {
				_ = adapter.Delete(context.Background(), key, false)
			})

			assert.Empty(t, adapter.WriteStream(context.Background(), key, strings.NewReader("hello world"), nil))
			vis, _ := adapter.Visibility(context.Background(), key)
			assert.Equal(t, adapters.VisibilityPublic, vis)
			mimeType, _ := adapter.MimeType(context.Background(), key)
			assert.Regexp(t, `^text/plain`, mimeType)
			headObjResp, _ := adapter.GetClient().HeadObject(context.Background(), &s3.HeadObjectInput{
				Bucket: awsTestBucket,
				Key:    aws.String(key),
			})
			assert.Empty(t, headObjResp.ObjectLockRetainUntilDate)
			assert.Empty(t, headObjResp.ObjectLockMode)
		})

		t.Run("should use visibility provided in the config", func(t *testing.T) {
			key := randomKey()
			t.Cleanup(func() {
				_ = adapter.Delete(context.Background(), key, false)
			})

			assert.Empty(t, adapter.WriteStream(context.Background(), key, strings.NewReader("hello world"), &adapters.S3WriteConfig{
				Visibility: adapters.VisibilityPrivate,
			}))
			vis, _ := adapter.Visibility(context.Background(), key)
			assert.Equal(t, adapters.VisibilityPrivate, vis)
		})

		t.Run("should use mime type provided in the config", func(t *testing.T) {
			key := randomKey()
			t.Cleanup(func() {
				_ = adapter.Delete(context.Background(), key, false)
			})

			assert.Empty(t, adapter.WriteStream(context.Background(), key, strings.NewReader("hello world"), &adapters.S3WriteConfig{
				ContentType: "audio/wav",
			}))
			mimeType, _ := adapter.MimeType(context.Background(), key)
			assert.Equal(t, "audio/wav", mimeType)
		})

		t.Run("should set lock mode to empty string if retain until is nil", func(t *testing.T) {
			key := randomKey()
			t.Cleanup(func() {
				_ = adapter.Delete(context.Background(), key, false)
			})

			assert.Empty(t, adapter.WriteStream(context.Background(), key, strings.NewReader("hello world"), &adapters.S3WriteConfig{
				RetentionLockMode: types.ObjectLockModeCompliance,
			}))
			headObjResp, _ := adapter.GetClient().HeadObject(context.Background(), &s3.HeadObjectInput{
				Bucket: awsTestBucket,
				Key:    aws.String(key),
			})
			assert.Empty(t, headObjResp.ObjectLockMode)
		})

		t.Run("should accept retain until and set lock mode to compliance if not specified", func(t *testing.T) {
			key := randomKey()
			t.Cleanup(func() {
				_ = adapter.Delete(context.Background(), key, false)
			})
			retainUntil := time.Now().Add(24 * time.Hour)

			assert.Empty(t, adapter.WriteStream(context.Background(), key, strings.NewReader("hello world"), &adapters.S3WriteConfig{
				RetainUntil: aws.Time(retainUntil),
			}))
			headObjResp, _ := adapter.GetClient().HeadObject(context.Background(), &s3.HeadObjectInput{
				Bucket: awsTestBucket,
				Key:    aws.String(key),
			})
			assert.NotEmpty(t, headObjResp.ObjectLockRetainUntilDate)
			assert.LessOrEqual(t, int(math.Abs(retainUntil.Sub(aws.ToTime(headObjResp.ObjectLockRetainUntilDate)).Seconds())), 3)
			assert.Equal(t, types.ObjectLockModeCompliance, headObjResp.ObjectLockMode)
		})

		t.Run("should accept lock mode if provided along with retain until", func(t *testing.T) {
			key := randomKey()
			t.Cleanup(func() {
				client := adapter.GetClient()
				paginator := s3.NewListObjectVersionsPaginator(client, &s3.ListObjectVersionsInput{
					Bucket: awsTestBucket,
					Prefix: aws.String(key),
				})
				for paginator.HasMorePages() {
					page, _ := paginator.NextPage(context.Background())
					for _, row := range page.Versions {
						_, _ = client.DeleteObject(context.Background(), &s3.DeleteObjectInput{
							Bucket:                    awsTestBucket,
							Key:                       row.Key,
							VersionId:                 row.VersionId,
							BypassGovernanceRetention: aws.Bool(true),
						})
					}
				}
			})
			retainUntil := time.Now().Add(24 * time.Hour)

			assert.Empty(t, adapter.WriteStream(context.Background(), key, strings.NewReader("hello world"), &adapters.S3WriteConfig{
				RetainUntil:       aws.Time(retainUntil),
				RetentionLockMode: types.ObjectLockModeGovernance,
			}))
			headObjResp, _ := adapter.GetClient().HeadObject(context.Background(), &s3.HeadObjectInput{
				Bucket: awsTestBucket,
				Key:    aws.String(key),
			})
			assert.NotEmpty(t, headObjResp.ObjectLockRetainUntilDate)
			assert.LessOrEqual(t, int(math.Abs(retainUntil.Sub(aws.ToTime(headObjResp.ObjectLockRetainUntilDate)).Seconds())), 3)
			assert.Equal(t, types.ObjectLockModeGovernance, headObjResp.ObjectLockMode)
		})

		t.Run("should create new versions for existing object", func(t *testing.T) {
			key, versionId := setupS3FileForTest(t, adapter, nil)
			t.Cleanup(func() {
				_ = adapter.Delete(context.Background(), key, false)
			})

			assert.Empty(t, adapter.WriteStream(context.Background(), key, strings.NewReader("some text"), nil))
			verRes, _ := adapter.GetClient().ListObjectVersions(context.Background(), &s3.ListObjectVersionsInput{
				Bucket: awsTestBucket,
				Prefix: aws.String(key),
			})
			assert.Len(t, verRes.Versions, 2)
			assert.NotEqual(t, versionId, *verRes.Versions[0].VersionId)
			assert.Equal(t, versionId, *verRes.Versions[1].VersionId)

			v1Content, _ := adapter.Read(context.Background(), key+"?"+adapters.VersionIdKey+"="+versionId)
			v2Content, _ := adapter.Read(context.Background(), key+"?"+adapters.VersionIdKey+"="+*verRes.Versions[0].VersionId)
			assert.Equal(t, []byte("hello world"), v1Content)
			assert.Equal(t, []byte("some text"), v2Content)
		})

		t.Run("should return error when visibility mode is invalid", func(t *testing.T) {
			err := adapter.WriteStream(context.Background(), randomKey(), strings.NewReader("hello"), &adapters.S3WriteConfig{
				Visibility: adapters.VisibilityMode(randomKey()),
			})
			assert.ErrorIs(t, err, adapters.ErrInvalidVisibilityMode)
		})
	})

	t.Run("Size", func(t *testing.T) {
		key, oldVersionId := setupS3FileForTest(t, adapter, nil)
		_ = adapter.Write(context.Background(), key, []byte("this is next version"), nil)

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
			assert.Equal(t, uint(0), size)
			assert.NotEmpty(t, err)
		})

		t.Run("should return error when exceeds context deadline", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
			defer cancel()

			size, err := adapter.Size(ctx, key)
			assert.Equal(t, uint(0), size)
			assert.ErrorIs(t, context.DeadlineExceeded, err)
		})

		t.Run("should return error for non existing key", func(t *testing.T) {
			size, err := adapter.Size(context.Background(), randomKey())
			assert.Equal(t, uint(0), size)
			var apiErr *awshttp.ResponseError
			assert.ErrorAs(t, err, &apiErr)
			assert.Equal(t, http.StatusNotFound, apiErr.Response.StatusCode)
		})

		t.Run("should return error for malformed version id", func(t *testing.T) {
			size, err := adapter.Size(context.Background(), key+"?"+adapters.VersionIdKey+"="+randomKey())
			assert.Equal(t, uint(0), size)
			assert.NotEmpty(t, err)
			var re *awshttp.ResponseError
			assert.ErrorAs(t, err, &re)
			assert.Equal(t, http.StatusBadRequest, re.Response.StatusCode)
		})

		t.Run("should return error for invalid version id of existing key", func(t *testing.T) {
			_, incorrectVersionId := setupS3FileForTest(t, adapter, nil)

			size, err := adapter.Size(context.Background(), key+"?"+adapters.VersionIdKey+"="+incorrectVersionId)
			assert.Equal(t, uint(0), size)
			var re *awshttp.ResponseError
			assert.ErrorAs(t, err, &re)
			assert.Equal(t, http.StatusNotFound, re.Response.StatusCode)
		})

		t.Run("should return size of the latest version if version id is not provided", func(t *testing.T) {
			size, err := adapter.Size(context.Background(), key)
			assert.Empty(t, err)
			assert.Equal(t, uint(20), size)
		})

		t.Run("should return size of the specific version of the existing project", func(t *testing.T) {
			size, err := adapter.Size(context.Background(), key+"?"+adapters.VersionIdKey+"="+oldVersionId)
			assert.Empty(t, err)
			assert.Equal(t, uint(11), size)
		})
	})

	t.Run("Read", func(t *testing.T) {
		key, oldVersionId := setupS3FileForTest(t, adapter, nil)
		_ = adapter.Write(context.Background(), key, []byte("this is next version"), nil)

		t.Run("should return error when path is invalid url", func(t *testing.T) {
			content, err := adapter.Read(context.Background(), "http://test:abc{DEf1=ghi@localhost:21/dir")
			assert.Empty(t, content)
			urlErr := new(url.Error)
			assert.ErrorAs(t, err, &urlErr)
			assert.Equal(t, "parse", urlErr.Op)
			assert.EqualError(t, urlErr.Err, "net/url: invalid userinfo")
		})

		t.Run("should return error when path is empty", func(t *testing.T) {
			buf, err := adapter.Read(context.Background(), "")
			assert.Empty(t, buf)
			assert.NotEmpty(t, err)
		})

		t.Run("should return error when exceeds context deadline", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
			defer cancel()

			buf, err := adapter.Read(ctx, key)
			assert.Empty(t, buf)
			assert.ErrorIs(t, context.DeadlineExceeded, err)
		})

		t.Run("should return error for non existing key", func(t *testing.T) {
			buf, err := adapter.Read(context.Background(), randomKey())
			assert.Empty(t, buf)
			var apiErr *awshttp.ResponseError
			assert.ErrorAs(t, err, &apiErr)
			assert.Equal(t, http.StatusNotFound, apiErr.Response.StatusCode)
		})

		t.Run("should return error for malformed version id", func(t *testing.T) {
			buf, err := adapter.Read(context.Background(), key+"?"+adapters.VersionIdKey+"="+randomKey())
			assert.Empty(t, buf)
			assert.NotEmpty(t, err)
			var re *awshttp.ResponseError
			assert.ErrorAs(t, err, &re)
			assert.Equal(t, http.StatusBadRequest, re.Response.StatusCode)
		})

		t.Run("should return error for invalid version id of existing key", func(t *testing.T) {
			_, incorrectVersionId := setupS3FileForTest(t, adapter, nil)

			buf, err := adapter.Read(context.Background(), key+"?"+adapters.VersionIdKey+"="+incorrectVersionId)
			assert.Empty(t, buf)
			var re *awshttp.ResponseError
			assert.ErrorAs(t, err, &re)
			assert.Equal(t, http.StatusNotFound, re.Response.StatusCode)
		})

		t.Run("should return size of the latest version if version id is not provided", func(t *testing.T) {
			buf, err := adapter.Read(context.Background(), key)
			assert.Equal(t, []byte("this is next version"), buf)
			assert.Empty(t, err)
		})

		t.Run("should return size of the specific version of the existing project", func(t *testing.T) {
			buf, err := adapter.Read(context.Background(), key+"?"+adapters.VersionIdKey+"="+oldVersionId)
			assert.Equal(t, []byte("hello world"), buf)
			assert.Empty(t, err)
		})
	})

	t.Run("ReadStream", func(t *testing.T) {
		key, oldVersionId := setupS3FileForTest(t, adapter, nil)
		_ = adapter.Write(context.Background(), key, []byte("this is next version"), nil)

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
			assert.NotEmpty(t, err)
		})

		t.Run("should return error when exceeds context deadline", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
			defer cancel()

			reader, err := adapter.ReadStream(ctx, key)
			assert.Empty(t, reader)
			assert.ErrorIs(t, context.DeadlineExceeded, err)
		})

		t.Run("should return error for non existing key", func(t *testing.T) {
			reader, err := adapter.ReadStream(context.Background(), randomKey())
			assert.Empty(t, reader)
			var apiErr *awshttp.ResponseError
			assert.ErrorAs(t, err, &apiErr)
			assert.Equal(t, http.StatusNotFound, apiErr.Response.StatusCode)
		})

		t.Run("should return error for malformed version id", func(t *testing.T) {
			reader, err := adapter.ReadStream(context.Background(), key+"?"+adapters.VersionIdKey+"="+randomKey())
			assert.Empty(t, reader)
			assert.NotEmpty(t, err)
			var re *awshttp.ResponseError
			assert.ErrorAs(t, err, &re)
			assert.Equal(t, http.StatusBadRequest, re.Response.StatusCode)
		})

		t.Run("should return error for invalid version id of existing key", func(t *testing.T) {
			_, incorrectVersionId := setupS3FileForTest(t, adapter, nil)

			reader, err := adapter.ReadStream(context.Background(), key+"?"+adapters.VersionIdKey+"="+incorrectVersionId)
			assert.Empty(t, reader)
			var re *awshttp.ResponseError
			assert.ErrorAs(t, err, &re)
			assert.Equal(t, http.StatusNotFound, re.Response.StatusCode)
		})

		t.Run("should return size of the latest version if version id is not provided", func(t *testing.T) {
			reader, err := adapter.ReadStream(context.Background(), key)
			assert.Empty(t, err)
			defer func(reader io.ReadCloser) {
				_ = reader.Close()
			}(reader)

			content, _ := io.ReadAll(reader)
			assert.Equal(t, []byte("this is next version"), content)
		})

		t.Run("should return size of the specific version of the existing project", func(t *testing.T) {
			reader, err := adapter.ReadStream(context.Background(), key+"?"+adapters.VersionIdKey+"="+oldVersionId)
			assert.Empty(t, err)
			defer func(reader io.ReadCloser) {
				_ = reader.Close()
			}(reader)

			content, _ := io.ReadAll(reader)
			assert.Equal(t, []byte("hello world"), content)
		})
	})

	t.Run("MimeType", func(t *testing.T) {
		key, oldVersionId := setupS3FileForTest(t, adapter, &adapters.S3WriteConfig{ContentType: "audio/file"})
		pdfResponse, err := http.Get("https://pdfobject.com/pdf/sample.pdf")
		if err != nil {
			t.Error(err)
			t.Fail()
			return
		}
		defer func(Body io.ReadCloser) {
			_ = Body.Close()
		}(pdfResponse.Body)

		_ = adapter.WriteStream(context.Background(), key, pdfResponse.Body, nil)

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
			assert.NotEmpty(t, err)
		})

		t.Run("should return error when exceeds context deadline", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
			defer cancel()

			mimeType, err := adapter.MimeType(ctx, key)
			assert.Empty(t, mimeType)
			assert.ErrorIs(t, context.DeadlineExceeded, err)
		})

		t.Run("should return error for non existing key", func(t *testing.T) {
			mimeType, err := adapter.MimeType(context.Background(), randomKey())
			assert.Empty(t, mimeType)
			var apiErr *awshttp.ResponseError
			assert.ErrorAs(t, err, &apiErr)
			assert.Equal(t, http.StatusNotFound, apiErr.Response.StatusCode)
		})

		t.Run("should return error for malformed version id", func(t *testing.T) {
			mimeType, err := adapter.MimeType(context.Background(), key+"?"+adapters.VersionIdKey+"="+randomKey())
			assert.Empty(t, mimeType)
			assert.NotEmpty(t, err)
			var re *awshttp.ResponseError
			assert.ErrorAs(t, err, &re)
			assert.Equal(t, http.StatusBadRequest, re.Response.StatusCode)
		})

		t.Run("should return error for invalid version id of existing key", func(t *testing.T) {
			_, incorrectVersionId := setupS3FileForTest(t, adapter, nil)

			mimeType, err := adapter.MimeType(context.Background(), key+"?"+adapters.VersionIdKey+"="+incorrectVersionId)
			assert.Empty(t, mimeType)
			var re *awshttp.ResponseError
			assert.ErrorAs(t, err, &re)
			assert.Equal(t, http.StatusNotFound, re.Response.StatusCode)
		})

		t.Run("should return mime type of the latest version if version id is not provided", func(t *testing.T) {
			mimeType, err := adapter.MimeType(context.Background(), key)
			assert.Regexp(t, `^application/pdf`, mimeType)
			assert.Empty(t, err)
		})

		// This also confirms that meta-data content type is preferred first.
		t.Run("should return mime type of the specific version of the existing project", func(t *testing.T) {
			mimeType, err := adapter.MimeType(context.Background(), key+"?"+adapters.VersionIdKey+"="+oldVersionId)
			assert.Regexp(t, `^audio/file`, mimeType)
			assert.Empty(t, err)
		})
	})

	t.Run("ListContents", func(t *testing.T) {
		singleKey, _ := setupS3FileForTest(t, adapter, nil)
		dirKey := randomKey()
		keys := []string{
			dirKey + "/" + randomKey(),
			dirKey + "/" + randomKey(),
			dirKey + "/" + randomKey(),
			dirKey + "/" + randomKey(),
			dirKey + "/" + randomKey(),
		}
		for _, key := range keys {
			_ = adapter.Write(context.Background(), key, []byte("hello"), nil)
		}
		t.Cleanup(func() {
			_ = adapter.Delete(context.Background(), dirKey, true)
		})

		t.Run("should return error if context deadline exceeds", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
			defer cancel()

			files, err := adapter.ListContents(ctx, "", false)
			assert.Empty(t, files)
			assert.ErrorIs(t, context.DeadlineExceeded, err)
		})

		t.Run("should return empty if prefix path does not match", func(t *testing.T) {
			files, err := adapter.ListContents(context.Background(), randomKey(), false)
			assert.Empty(t, files)
			assert.Empty(t, err)
		})

		t.Run("should return files in the current directory", func(t *testing.T) {
			files, err := adapter.ListContents(context.Background(), "", false)
			assert.Empty(t, err)
			assert.GreaterOrEqual(t, len(files), 1)
			assert.Contains(t, files, singleKey)
			assert.Contains(t, files, dirKey+"/")
		})

		t.Run("should treat path as prefix", func(t *testing.T) {
			files, err := adapter.ListContents(context.Background(), singleKey[:4], false)
			assert.Len(t, files, 1)
			assert.Equal(t, files[0], singleKey)
			assert.Empty(t, err)

			files, err = adapter.ListContents(context.Background(), dirKey, true)
			assert.Len(t, files, len(keys))
			for _, key := range keys {
				assert.Contains(t, files, key)
			}
			assert.Empty(t, err)
		})

		t.Run("should return all the files recursively in the directory if exists", func(t *testing.T) {
			files, err := adapter.ListContents(context.Background(), "", true)
			assert.Empty(t, err)
			assert.GreaterOrEqual(t, len(files), 6)
			assert.Contains(t, files, singleKey)
			for _, key := range keys {
				assert.Contains(t, files, key)
			}
		})
	})

	t.Run("LastModified", func(t *testing.T) {
		key, _ := setupS3FileForTest(t, adapter, nil)

		t.Run("should return error when path is empty", func(t *testing.T) {
			modTime, err := adapter.LastModified(context.Background(), "")
			assert.Empty(t, modTime)
			assert.NotEmpty(t, err)
		})

		t.Run("should return error when exceeds context deadline", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
			defer cancel()

			modTime, err := adapter.LastModified(ctx, key)
			assert.Empty(t, modTime)
			assert.ErrorIs(t, context.DeadlineExceeded, err)
		})

		t.Run("should return error for non existing key", func(t *testing.T) {
			modTime, err := adapter.LastModified(context.Background(), randomKey())
			assert.Empty(t, modTime)
			var apiErr *awshttp.ResponseError
			assert.ErrorAs(t, err, &apiErr)
			assert.Equal(t, http.StatusNotFound, apiErr.Response.StatusCode)
		})

		t.Run("should not use versionId confirming it is not used", func(t *testing.T) {
			t.Run("provided malformed version id", func(t *testing.T) {
				modTime, err := adapter.LastModified(context.Background(), key+"?"+adapters.VersionIdKey+"="+randomKey())
				assert.NotEmpty(t, modTime)
				assert.Empty(t, err)
			})

			t.Run("provided invalid version id of existing key", func(t *testing.T) {
				_, incorrectVersionId := setupS3FileForTest(t, adapter, nil)

				modTime, err := adapter.LastModified(context.Background(), key+"?"+adapters.VersionIdKey+"="+incorrectVersionId)
				assert.NotEmpty(t, modTime)
				assert.Empty(t, err)
			})

		})

		t.Run("should return the mod time of the latest version", func(t *testing.T) {
			oldModTime, err := adapter.LastModified(context.Background(), key)
			assert.NotEmpty(t, oldModTime)
			assert.Empty(t, err)

			time.Sleep(5 * time.Second)

			_ = adapter.Write(context.Background(), key, []byte("testing"), nil)

			newModTime, err := adapter.LastModified(context.Background(), key)
			assert.NotEmpty(t, newModTime)
			assert.Empty(t, err)
			assert.True(t, oldModTime.Before(*newModTime))

		})
	})

	t.Run("Delete", func(t *testing.T) {
		key, versionId := setupS3FileForTest(t, adapter, nil)

		t.Run("should return error when path is invalid url", func(t *testing.T) {
			err := adapter.Delete(context.Background(), "http://test:abc{DEf1=ghi@localhost:21/dir", false)
			urlErr := new(url.Error)
			assert.ErrorAs(t, err, &urlErr)
			assert.Equal(t, "parse", urlErr.Op)
			assert.EqualError(t, urlErr.Err, "net/url: invalid userinfo")
		})

		t.Run("should return error when path is empty", func(t *testing.T) {
			assert.NotEmpty(t, adapter.Delete(context.Background(), "", false))
		})

		t.Run("should return error when exceeds context deadline", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
			defer cancel()

			assert.ErrorIs(t, context.DeadlineExceeded, adapter.Delete(ctx, key, false))
		})

		t.Run("should not return error for non existing key", func(t *testing.T) {
			assert.Nil(t, adapter.Delete(context.Background(), randomKey(), false))
		})

		t.Run("should return error for malformed version id", func(t *testing.T) {
			err := adapter.Delete(context.Background(), key+"?"+adapters.VersionIdKey+"="+randomKey(), false)
			assert.NotEmpty(t, err)
			var re *awshttp.ResponseError
			assert.ErrorAs(t, err, &re)
			assert.Equal(t, http.StatusBadRequest, re.Response.StatusCode)
		})

		t.Run("should not return error for invalid version id of existing key", func(t *testing.T) {
			_, incorrectVersionId := setupS3FileForTest(t, adapter, nil)

			assert.Nil(t, adapter.Delete(context.Background(), key+"?"+adapters.VersionIdKey+"="+incorrectVersionId, false))
		})

		t.Run("should prune the object and all its versions if not specified", func(t *testing.T) {
			key := randomKey()
			_ = adapter.Write(context.Background(), key, []byte("hello."), nil)
			_ = adapter.Write(context.Background(), key, []byte("world."), nil)
			_ = adapter.Write(context.Background(), key, []byte("hello world."), nil)
			_ = adapter.Write(context.Background(), key, []byte("hello world!"), nil)

			assert.Nil(t, adapter.Delete(context.Background(), key, false))
			exists, _ := adapter.Exists(context.Background(), key)
			assert.False(t, exists)
		})

		t.Run("should delete specific version id", func(t *testing.T) {
			_ = adapter.Write(context.Background(), key, []byte("hello...."), nil)
			objVerResp, _ := adapter.GetClient().ListObjectVersions(context.Background(), &s3.ListObjectVersionsInput{
				Bucket: awsTestBucket,
				Prefix: aws.String(key),
			})
			latestVersionId := *objVerResp.Versions[0].VersionId

			err := adapter.Delete(context.Background(), key+"?"+adapters.VersionIdKey+"="+versionId, false)
			assert.Nil(t, err)
			exists, _ := adapter.Exists(context.Background(), key+"?"+adapters.VersionIdKey+"="+versionId)
			assert.False(t, exists)
			exists, _ = adapter.Exists(context.Background(), key+"?"+adapters.VersionIdKey+"="+latestVersionId)
			assert.True(t, exists)
		})

		t.Run("should delete folder iff recursive is set to true", func(t *testing.T) {
			dirKey := randomKey()
			keys := []string{
				dirKey + "/" + randomKey(),
				dirKey + "/" + randomKey(),
				dirKey + "/" + randomKey(),
				dirKey + "/" + randomKey(),
				dirKey + "/" + randomKey(),
			}
			for _, key := range keys {
				_ = adapter.Write(context.Background(), key, []byte("hello"), nil)
			}

			assert.Nil(t, adapter.Delete(context.Background(), dirKey, true))

			files, _ := adapter.ListContents(context.Background(), dirKey, true)
			assert.Len(t, files, 0)
		})
	})
}
