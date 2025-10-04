package adapters

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/feature/s3/manager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/gabriel-vasile/mimetype"
)

type s3adapter struct {
	client          *s3.Client
	bucketName      string
	visibilityToACL map[VisibilityMode]types.ObjectCannedACL
}

// S3PublicUrlConfig configures the generation of a public URL for an S3 object.
// Expiry is an optional expiration time for the URL (if supported by the backend).
type S3PublicUrlConfig struct {
	Expiry *time.Time
	// The HTTP Method to use (GET, PUT, POST, etc.)
	Method string
}

// S3WriteConfig configures how an object is written to S3.
type S3WriteConfig struct {
	// Visibility controls the ACL, ContentType sets the MIME type, and Tagging applies S3 tags.
	Visibility VisibilityMode
	// ContentType contains the MIME type for the object
	ContentType       string
	RetainUntil       *time.Time
	RetentionLockMode types.ObjectLockMode
}

// NewS3Adapter creates a new S3 adapter for the given AWS configuration and bucket name.
//
// This function initializes an S3 client using the provided AWS config, then checks if the specified
// bucket exists and is accessible by performing a HeadBucket request. If the bucket is not accessible,
// an error is returned.
//
// Optionally, a custom mapping from visibility modes to S3 canned ACLs can be provided via the
// `visibility` parameter. If nil, default mappings for public and private visibility are used.
//
// Parameters:
//   - ctx: Context for cancellation and timeout control.
//   - cfg: AWS configuration object.
//   - bucketName: Name of the S3 bucket to operate on.
//   - visibility: Optional map of VisibilityMode to types.ObjectCannedACL. If nil, defaults are used.
//
// Returns:
//   - S3Adapter: The initialized adapter instance for S3 operations.
//   - error: Any error encountered during initialization or bucket validation.
func NewS3Adapter(ctx context.Context, cfg aws.Config, bucketName string, visibility map[VisibilityMode]types.ObjectCannedACL) (S3Adapter, error) {
	client := s3.NewFromConfig(cfg)
	errChan := makeErrChan()

	go func() {
		_, err := client.HeadBucket(ctx, &s3.HeadBucketInput{
			Bucket: aws.String(bucketName),
		})
		errChan <- err
	}()

	err := waitForErr(ctx, errChan)
	if err != nil {
		return nil, err
	}

	if visibility == nil {
		visibility = map[VisibilityMode]types.ObjectCannedACL{
			VisibilityPrivate: types.ObjectCannedACLPrivate,
			VisibilityPublic:  types.ObjectCannedACLPublicRead,
		}
	}

	return &s3adapter{client: client, bucketName: bucketName, visibilityToACL: visibility}, nil
}

func (a *s3adapter) validateAndParseS3Path(path string) (*string, *string, error) {
	path = strings.TrimSpace(path)
	parsedUrl, err := url.Parse(path)
	if err != nil {
		return nil, nil, err
	}
	parsedPath := strings.TrimLeft(strings.TrimSpace(parsedUrl.Path), "/")
	if len(parsedPath) == 0 {
		return nil, nil, errors.New("object key is empty")
	}
	versionId := strings.TrimLeft(strings.TrimSpace(parsedUrl.Query().Get(VersionIdKey)), "/")
	if len(versionId) == 0 {
		return aws.String(parsedPath), nil, nil
	}
	return aws.String(parsedPath), aws.String(versionId), nil
}

func (a *s3adapter) deleteAllVersions(ctx context.Context, key string) error {
	paginator := s3.NewListObjectVersionsPaginator(a.client, &s3.ListObjectVersionsInput{
		Bucket: aws.String(a.bucketName),
		Prefix: aws.String(key),
	})

	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return err
		}

		toDelete := make([]types.ObjectIdentifier, 0)
		for _, ver := range page.Versions {
			if *ver.Key == key {
				toDelete = append(toDelete, types.ObjectIdentifier{
					Key:       ver.Key,
					VersionId: ver.VersionId,
				})
			}
		}

		for _, delMarker := range page.DeleteMarkers {
			if *delMarker.Key == key { //coverage:ignore
				toDelete = append(toDelete, types.ObjectIdentifier{
					Key:       delMarker.Key,
					VersionId: delMarker.VersionId,
				})
			}
		}

		if len(toDelete) > 0 {
			_, err = a.client.DeleteObjects(ctx, &s3.DeleteObjectsInput{
				Bucket: aws.String(a.bucketName),
				Delete: &types.Delete{
					Objects: toDelete,
					Quiet:   aws.Bool(true),
				},
			})
			if err != nil { //coverage:ignore
				return fmt.Errorf("delete objects failed: %w", err)
			}
		}
	}
	return nil
}

func (a *s3adapter) Delete(ctx context.Context, path string, recurse bool) error {
	errChan := makeErrChan()

	s3Key, versionId, err := a.validateAndParseS3Path(path)
	if err != nil {
		return err
	}

	go func() {
		defer close(errChan)

		// Single file case
		if !recurse {
			if versionId != nil {
				_, err := a.client.DeleteObject(ctx, &s3.DeleteObjectInput{
					Bucket:    aws.String(a.bucketName),
					Key:       s3Key,
					VersionId: versionId,
				})
				errChan <- err
			} else {
				errChan <- a.deleteAllVersions(ctx, *s3Key)
			}

			return
		}

		// User wants to delete all the nested objects in the directory
		// Request will return error only in case of network issue or context deadline exceeds
		keys, err := a.ListContents(ctx, path, recurse)
		if err != nil { //coverage:ignore
			errChan <- err
			return
		}

		wg := new(sync.WaitGroup)

		// TODO: Cancel all the goroutines on first error.
		// However there will be no way to test it out and include in coverage.
		for _, key := range keys {
			wg.Add(1)

			go func(k string, wg *sync.WaitGroup) {
				defer wg.Done()

				// The failures are from API, that means developers of GoFSX have messed up
				if err := a.deleteAllVersions(ctx, k); err != nil { //coverage:ignore
					errChan <- err
				}
			}(key, wg)
		}

		wg.Wait()

		errChan <- nil
	}()

	return waitForErr(ctx, errChan)
}

func (a *s3adapter) LastModified(ctx context.Context, path string) (*time.Time, error) {
	modTimeChan, errChan := makeValueErrChans[*time.Time]()

	s3Key, _, err := a.validateAndParseS3Path(path)
	if err != nil {
		return nil, err
	}
	go func() {
		defer close(errChan)
		defer close(modTimeChan)

		response, err := a.client.HeadObject(ctx, &s3.HeadObjectInput{
			Bucket: aws.String(a.bucketName),
			Key:    s3Key,
		})
		if err != nil {
			errChan <- err
		} else {
			modTimeChan <- response.LastModified
		}
	}()

	return waitForValueOrErr(ctx, modTimeChan, errChan)
}

func (a *s3adapter) ListContents(ctx context.Context, path string, recurse bool) ([]string, error) {
	keysChan, errChan := makeValueErrChans[[]string]()

	go func() {
		defer close(keysChan)
		defer close(errChan)

		var keys []string
		delimiter := ""
		if !recurse {
			delimiter = "/"
		}

		paginator := s3.NewListObjectsV2Paginator(a.client, &s3.ListObjectsV2Input{
			Bucket:    aws.String(a.bucketName),
			Prefix:    aws.String(path),
			Delimiter: aws.String(delimiter),
		})

		for paginator.HasMorePages() {
			page, err := paginator.NextPage(ctx)
			if err != nil {
				errChan <- fmt.Errorf("listing objects failed: %w", err)
				return
			}

			for _, obj := range page.Contents {
				keys = append(keys, *obj.Key)
			}

			for _, obj := range page.CommonPrefixes {
				keys = append(keys, *obj.Prefix)
			}

		}

		keysChan <- keys
	}()

	return waitForValueOrErr(ctx, keysChan, errChan)
}

func (a *s3adapter) MimeType(ctx context.Context, path string) (string, error) {
	mimeChan, errChan := makeValueErrChans[string]()

	s3Key, versionId, err := a.validateAndParseS3Path(path)
	if err != nil {
		return "", err
	}

	go func() {
		defer close(errChan)
		defer close(mimeChan)

		response, err := a.client.HeadObject(ctx, &s3.HeadObjectInput{
			Bucket:    aws.String(a.bucketName),
			Key:       s3Key,
			VersionId: versionId,
		})
		if err != nil {
			errChan <- err
			return
		} else if contentType := aws.ToString(response.ContentType); contentType != "" {
			mimeChan <- contentType
			return
		}

		// Most probably this will return context expiry error
		reader, err := a.ReadStream(ctx, path)
		if err != nil { //coverage:ignore
			errChan <- err
			return
		}
		defer func(reader io.ReadCloser) {
			_ = reader.Close()
		}(reader)

		// TODO: Find a way to mock the reader to return error
		if mimeType, err := mimetype.DetectReader(reader); err != nil { //coverage:ignore
			errChan <- err
		} else {
			mimeChan <- mimeType.String()
		}
	}()

	return waitForValueOrErr(ctx, mimeChan, errChan)
}

func (a *s3adapter) Read(ctx context.Context, path string) ([]byte, error) {
	reader, err := a.ReadStream(ctx, path)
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

func (a *s3adapter) ReadStream(ctx context.Context, path string) (io.ReadCloser, error) {
	readerChan, errChan := makeValueErrChans[io.ReadCloser]()

	s3Key, versionId, err := a.validateAndParseS3Path(path)
	if err != nil {
		return nil, err
	}

	go func() {
		defer close(errChan)
		defer close(readerChan)

		if response, err := a.client.GetObject(ctx, &s3.GetObjectInput{
			Bucket:    aws.String(a.bucketName),
			Key:       s3Key,
			VersionId: versionId,
		}); err != nil {
			errChan <- err
		} else {
			readerChan <- response.Body
		}
	}()

	return waitForValueOrErr(ctx, readerChan, errChan)

}

func (a *s3adapter) Size(ctx context.Context, path string) (uint, error) {
	sizeChan, errChan := makeValueErrChans[uint]()

	s3Key, versionId, err := a.validateAndParseS3Path(path)
	if err != nil {
		return 0, err
	}

	go func() {
		defer close(sizeChan)
		defer close(errChan)

		response, err := a.client.HeadObject(ctx, &s3.HeadObjectInput{
			Bucket:    aws.String(a.bucketName),
			Key:       s3Key,
			VersionId: versionId,
		})

		if err != nil {
			errChan <- err
		} else {
			// The HeadObject response will always contain numeric value.
			sizeChan <- uint(aws.ToInt64(response.ContentLength))
		}
	}()

	return waitForValueOrErr(ctx, sizeChan, errChan)
}

func (a *s3adapter) Write(ctx context.Context, path string, content []byte, config *S3WriteConfig) error {
	return a.WriteStream(ctx, path, bytes.NewBuffer(content), config)
}

func (a *s3adapter) WriteStream(ctx context.Context, path string, stream io.Reader, config *S3WriteConfig) error {
	errChan := makeErrChan()

	if config == nil {
		config = &S3WriteConfig{}
	}
	if config.Visibility == "" {
		config.Visibility = VisibilityPublic
	} else if !validateVisibilityMode(config.Visibility) {
		return ErrInvalidVisibilityMode
	}
	if config.RetainUntil == nil {
		config.RetentionLockMode = ""
	} else if config.RetentionLockMode == "" {
		config.RetentionLockMode = types.ObjectLockModeCompliance
	}
	s3Key, _, err := a.validateAndParseS3Path(path)
	if err != nil {
		return err
	}
	go func() {
		defer close(errChan)

		uploader := manager.NewUploader(a.client)

		_, err := uploader.Upload(ctx, &s3.PutObjectInput{
			Bucket:                    aws.String(a.bucketName),
			Key:                       s3Key,
			ACL:                       a.visibilityToACL[config.Visibility],
			Body:                      stream,
			ContentType:               aws.String(config.ContentType),
			ObjectLockRetainUntilDate: config.RetainUntil,
			ObjectLockMode:            config.RetentionLockMode,
		})

		errChan <- err
	}()

	return waitForErr(ctx, errChan)
}

func (a *s3adapter) GetClient() *s3.Client {
	return a.client
}

func (a *s3adapter) GetPublicUrl(ctx context.Context, path string, config S3PublicUrlConfig) (*url.URL, http.Header, error) {
	urlChan, errChan := makeValueErrChans[gofsxurl]()

	s3Key, versionId, err := a.validateAndParseS3Path(path)
	if err != nil {
		return nil, nil, err
	}
	options := make([]func(*s3.PresignOptions), 0)
	if config.Expiry != nil && time.Until(*config.Expiry) > 0 {
		options = append(options, s3.WithPresignExpires(time.Until(*config.Expiry)))
	}
	presignClient := s3.NewPresignClient(a.client)
	method := strings.TrimSpace(strings.ToUpper(config.Method))

	go func() {
		defer close(urlChan)
		defer close(errChan)

		var presignedRequest *v4.PresignedHTTPRequest
		switch method {
		case http.MethodGet:
			// PresignGetObject does not make any network call.
			// S3 key and version id are both pre-validated.
			presignedRequest, _ = presignClient.PresignGetObject(ctx,
				&s3.GetObjectInput{
					Bucket:    aws.String(a.bucketName),
					Key:       s3Key,
					VersionId: versionId,
				},
				options...,
			)

		case http.MethodPut:
			presignedRequest, _ = presignClient.PresignPutObject(ctx,
				&s3.PutObjectInput{
					Bucket: aws.String(a.bucketName),
					Key:    s3Key,
				},
				options...,
			)
		default:
			errChan <- fmt.Errorf("method %s not supported", config.Method)
			return
		}

		// The AWS SDK generated URLs will be guaranteed to be valid.
		parsedUrl, _ := url.Parse(presignedRequest.URL)
		urlChan <- gofsxurl{url: parsedUrl, headers: presignedRequest.SignedHeader}
	}()

	if signedUrl, err := waitForValueOrErr(ctx, urlChan, errChan); err != nil {
		return nil, nil, err
	} else {
		return signedUrl.url, signedUrl.headers, nil
	}
}

func (a *s3adapter) GetTemporaryUrl(_ context.Context, _ string, _ any) (*url.URL, http.Header, error) {
	return nil, nil, errors.New("use GetPublicUrl instead")
}

func (a *s3adapter) Copy(ctx context.Context, sourcePath string, destPath string) error {
	errChan := makeErrChan()

	srcS3Key, _, err := a.validateAndParseS3Path(sourcePath)
	if err != nil {
		return err
	}
	destS3Key, _, err := a.validateAndParseS3Path(destPath)
	if err != nil {
		return err
	}

	if *destS3Key == *srcS3Key {
		return errors.New("destPath should be different from sourcePath")
	}

	go func() {
		defer close(errChan)

		_, err := a.client.CopyObject(ctx, &s3.CopyObjectInput{
			Bucket:     aws.String(a.bucketName),
			CopySource: aws.String(fmt.Sprintf("%s/%s", a.bucketName, *srcS3Key)),
			Key:        destS3Key,
		})
		errChan <- err
	}()

	return waitForErr(ctx, errChan)
}

func (a *s3adapter) Move(ctx context.Context, sourcePath string, destPath string) error {
	// RenameObject works only with directory buckets
	// It's not the platform-agnostic
	if err := a.Copy(ctx, sourcePath, destPath); err != nil {
		return err
	} else if err = a.Delete(ctx, sourcePath, false); err != nil { //coverage:ignore
		return err
	}

	return nil
}

func (a *s3adapter) ComputeChecksum(ctx context.Context, path string, hash hash.Hash) (string, error) {
	csChan, errChan := makeValueErrChans[string]()

	s3Key, versionId, err := a.validateAndParseS3Path(path)
	if err != nil {
		return "", err
	}

	go func() {
		defer close(csChan)
		defer close(errChan)

		object, err := a.client.GetObject(ctx, &s3.GetObjectInput{
			Bucket:    aws.String(a.bucketName),
			Key:       s3Key,
			VersionId: versionId,
		})
		if err != nil {
			errChan <- err
			return
		}

		_, err = io.Copy(hash, object.Body)
		if err != nil {
			errChan <- err
			return
		}
		csChan <- hex.EncodeToString(hash.Sum(nil))
	}()

	return waitForValueOrErr(ctx, csChan, errChan)
}

func (a *s3adapter) Visibility(ctx context.Context, path string) (VisibilityMode, error) {
	visChan, errChan := makeValueErrChans[VisibilityMode]()

	s3Key, versionId, err := a.validateAndParseS3Path(path)
	if err != nil {
		return "", err
	}

	go func() {
		defer close(errChan)
		defer close(visChan)

		objAcl, err := a.client.GetObjectAcl(ctx, &s3.GetObjectAclInput{
			Bucket:    aws.String(a.bucketName),
			Key:       s3Key,
			VersionId: versionId,
		})
		if err != nil {
			errChan <- err
			return
		}

		for _, grant := range objAcl.Grants {
			if grant.Grantee != nil && grant.Grantee.URI != nil &&
				strings.HasSuffix(aws.ToString(grant.Grantee.URI), "AllUsers") &&
				grant.Permission == "READ" {
				visChan <- VisibilityPublic
				return
			}
		}

		visChan <- VisibilityPrivate
	}()

	return waitForValueOrErr(ctx, visChan, errChan)
}

func (a *s3adapter) SetVisibility(ctx context.Context, path string, visibility VisibilityMode) error {
	errChan := makeErrChan()

	if !validateVisibilityMode(visibility) {
		return ErrInvalidVisibilityMode
	}

	s3Key, versionId, err := a.validateAndParseS3Path(path)
	if err != nil {
		return err
	}

	go func() {
		defer close(errChan)

		_, err := a.client.PutObjectAcl(ctx, &s3.PutObjectAclInput{
			Bucket:    aws.String(a.bucketName),
			Key:       s3Key,
			ACL:       a.visibilityToACL[visibility],
			VersionId: versionId,
		})
		errChan <- err
	}()

	return waitForErr(ctx, errChan)
}

func (a *s3adapter) Exists(ctx context.Context, path string) (bool, error) {
	existsChan, errChan := makeValueErrChans[bool]()

	s3Key, versionId, err := a.validateAndParseS3Path(path)
	if err != nil {
		return false, err
	}

	go func() {
		defer close(existsChan)
		defer close(errChan)

		_, err := a.client.HeadObject(ctx, &s3.HeadObjectInput{
			Bucket:    aws.String(a.bucketName),
			Key:       s3Key,
			VersionId: versionId,
		})

		if err != nil {
			var nfe *types.NotFound
			if errors.As(err, &nfe) {
				existsChan <- false
			} else {
				errChan <- err
			}
		}
		existsChan <- true
	}()

	return waitForValueOrErr(ctx, existsChan, errChan)
}
