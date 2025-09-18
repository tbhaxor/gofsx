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
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/gabriel-vasile/mimetype"
)

type s3adapter struct {
	client          *s3.Client
	bucketName      string
	visibilityToACL map[VisibilityMode]types.ObjectCannedACL
}

func validateAndParseS3Path(path string) (*string, *string, error) {
	path = strings.TrimSpace(path)
	parsedUrl, err := url.Parse(path)
	if err != nil {
		return nil, nil, err
	}
	parsedPath := strings.TrimLeft(strings.TrimSpace(parsedUrl.Path), "/")
	if len(parsedPath) == 0 {
		return nil, nil, errors.New("object key is emptry")
	}
	versionId := strings.TrimLeft(strings.TrimSpace(parsedUrl.Query().Get(VersionIdKey)), "/")
	if len(versionId) == 0 {
		return aws.String(parsedPath), nil, nil
	}
	return aws.String(parsedPath), aws.String(versionId), nil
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

// NewS3Adapter creates a new S3 adapter for the given AWS config and bucket.
// Optionally, a custom visibility-to-ACL mapping can be provided. If nil, defaults are used.
// Returns an Adapter for S3 operations, or an error if the bucket does not exist or is inaccessible.
func NewS3Adapter(cfg aws.Config, bucketName string, visibility map[VisibilityMode]types.ObjectCannedACL) (S3Adapter, error) {
	client := s3.NewFromConfig(cfg)
	_, err := client.HeadBucket(context.Background(), &s3.HeadBucketInput{
		Bucket: aws.String(bucketName),
	})
	if err != nil {
		return nil, err
	}

	// if len(response.Buckets) == 0 || *response.Buckets[0].Name != bucketName {
	// 	return nil, errors.New("bucket does not exist")
	// }
	if visibility == nil {
		visibility = map[VisibilityMode]types.ObjectCannedACL{
			VisibilityPrivate: types.ObjectCannedACLPrivate,
			VisibilityPublic:  types.ObjectCannedACLPublicRead,
		}
	}

	return &s3adapter{client: client, bucketName: bucketName, visibilityToACL: visibility}, nil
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
			if *delMarker.Key == key {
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
			if err != nil {
				return fmt.Errorf("delete objects failed: %w", err)
			}
		}
	}
	return nil
}

func (a *s3adapter) Delete(ctx context.Context, path string, recurse bool) error {
	errChan := make(chan error, 1)

	s3Key, versionId, err := validateAndParseS3Path(path)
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
		keys, err := a.ListContents(ctx, path, recurse)
		if err != nil {
			errChan <- err
			return
		}

		wg := new(sync.WaitGroup)
		errs := make(chan error, len(keys))

		for _, key := range keys {
			wg.Add(1)
			go func(k string) {
				defer wg.Done()
				if err := a.deleteAllVersions(ctx, k); err != nil {
					errChan <- err
				}
			}(key)
		}

		wg.Wait()
		close(errs)

		// collect first error if any
		for e := range errs {
			errChan <- e
			return
		}

		errChan <- nil
	}()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-errChan:
		return err
	}
}

func (a *s3adapter) LastModified(ctx context.Context, path string) (*time.Time, error) {
	errChan := make(chan error, 1)
	timeChan := make(chan *time.Time, 1)

	s3Key, _, err := validateAndParseS3Path(path)
	if err != nil {
		return nil, err
	}
	go func() {
		defer close(errChan)
		defer close(timeChan)

		response, err := a.client.HeadObject(ctx, &s3.HeadObjectInput{
			Bucket: aws.String(a.bucketName),
			Key:    s3Key,
		})
		if err != nil {
			errChan <- err
		} else {
			timeChan <- response.LastModified
		}
	}()

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case err := <-errChan:
		return nil, err
	case modTime := <-timeChan:
		return modTime, nil
	}
}

func (a *s3adapter) ListContents(ctx context.Context, path string, recurse bool) ([]string, error) {
	keysChan := make(chan []string, 1)
	errChan := make(chan error, 1)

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
			} else if page == nil {
				continue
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

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case err := <-errChan:
		return nil, err
	case keys := <-keysChan:
		return keys, nil
	}
}

func (a *s3adapter) MimeType(ctx context.Context, path string) (string, error) {
	errChan := make(chan error, 1)
	mimeChan := make(chan string, 1)

	s3Key, versionId, err := validateAndParseS3Path(path)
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
		} else if response.ContentType != nil {
			mimeChan <- *response.ContentType
		} else {
			bytes, err := a.Read(ctx, path)
			if err != nil {
				errChan <- err
			}
			mime := mimetype.Detect(bytes)
			if mime == nil {
				errChan <- errors.New("mime-type could not be found")
			} else {
				mimeChan <- mime.String()
			}
		}
	}()

	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case err := <-errChan:
		return "", err
	case mime := <-mimeChan:
		return mime, nil
	}
}

func (a *s3adapter) Read(ctx context.Context, path string) ([]byte, error) {
	contentChan := make(chan []byte, 1)
	errChan := make(chan error, 1)

	s3Key, versionId, err := validateAndParseS3Path(path)
	if err != nil {
		return nil, err
	}

	go func() {
		defer close(errChan)
		defer close(contentChan)

		response, err := a.client.GetObject(ctx, &s3.GetObjectInput{
			Bucket:    aws.String(a.bucketName),
			Key:       s3Key,
			VersionId: versionId,
		})
		if err != nil {
			errChan <- err
		} else {
			bytes, err := io.ReadAll(response.Body)
			if err != nil {
				errChan <- err
			} else {
				contentChan <- bytes
			}
		}
	}()

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case err := <-errChan:
		return nil, err
	case content := <-contentChan:
		return content, nil
	}
}

func (a *s3adapter) Size(ctx context.Context, path string) (uint, error) {
	sizeChan := make(chan uint, 1)
	errChan := make(chan error, 1)

	s3Key, versionId, err := validateAndParseS3Path(path)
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
		} else if response.ContentLength != nil {
			sizeChan <- uint(*response.ContentLength)
		} else {
			bytes, err := a.Read(ctx, path)
			if err != nil {
				errChan <- err
			} else {
				sizeChan <- uint(len(bytes))
			}
		}
	}()

	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case err := <-errChan:
		return 0, err
	case size := <-sizeChan:
		return size, nil
	}
}

func (a *s3adapter) Write(ctx context.Context, path string, content []byte, config *S3WriteConfig) error {
	errChan := make(chan error, 1)
	if config == nil {
		config = &S3WriteConfig{
			Visibility: VisibilityPublic,
		}
	} else if config.Visibility == "" {
		config.Visibility = VisibilityPublic
	}

	if config.RetainUntil == nil {
		config.RetentionLockMode = ""
	} else if config.RetentionLockMode == "" {
		config.RetentionLockMode = types.ObjectLockModeCompliance
	}
	s3Key, _, err := validateAndParseS3Path(path)
	if err != nil {
		return err
	}
	go func() {
		defer close(errChan)

		if config.ContentType == "" {
			mime := mimetype.Detect(content)
			if mime != nil {
				config.ContentType = mime.String()
			}
		}
		_, err := a.client.PutObject(ctx, &s3.PutObjectInput{
			Bucket:                    aws.String(a.bucketName),
			Key:                       s3Key,
			ACL:                       a.visibilityToACL[config.Visibility],
			Body:                      bytes.NewBuffer(content),
			ContentType:               aws.String(config.ContentType),
			ObjectLockRetainUntilDate: config.RetainUntil,
			ObjectLockMode:            config.RetentionLockMode,
		})

		errChan <- err
	}()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-errChan:
		return err
	}
}

func (a *s3adapter) GetClient() *s3.Client {
	return a.client
}

func (a *s3adapter) GetPublicUrl(ctx context.Context, path string, config S3PublicUrlConfig) (string, error) {
	errChan := make(chan error, 1)
	urlChan := make(chan string, 1)

	s3Key, versionId, err := validateAndParseS3Path(path)
	if err != nil {
		return "", err
	}
	options := make([]func(*s3.PresignOptions), 0)
	if config.Expiry != nil && time.Until(*config.Expiry) > 0 {
		options = append(options, s3.WithPresignExpires(time.Until(*config.Expiry)))
	}
	presigner := s3.NewPresignClient(a.client)
	method := strings.TrimSpace(strings.ToUpper(config.Method))

	go func() {
		defer close(urlChan)
		defer close(errChan)

		switch method {
		case http.MethodGet:
			response, err := presigner.PresignGetObject(ctx,
				&s3.GetObjectInput{
					Bucket:    aws.String(a.bucketName),
					Key:       s3Key,
					VersionId: versionId,
				},
				options...,
			)
			if err != nil {
				errChan <- err
			} else {
				urlChan <- response.URL
			}

		case http.MethodPut:
			response, err := presigner.PresignPutObject(ctx,
				&s3.PutObjectInput{
					Bucket: aws.String(a.bucketName),
					Key:    s3Key,
				},
				options...,
			)
			if err != nil {
				errChan <- err
			} else {
				urlChan <- response.URL
			}
		default:
			errChan <- fmt.Errorf("method %s not supported", config.Method)
		}
	}()

	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case err := <-errChan:
		return "", err
	case publicUrl := <-urlChan:
		return publicUrl, nil
	}
}

func (a *s3adapter) GetTemporaryUrl(ctx context.Context, path string, config any) (string, error) {
	return "", errors.New("use GetPublicUrl instead")
}

func (a *s3adapter) Copy(ctx context.Context, sourcePath string, destPath string) error {
	errChan := make(chan error, 1)

	srcS3Key, _, err := validateAndParseS3Path(sourcePath)
	if err != nil {
		return err
	}
	destS3Key, _, err := validateAndParseS3Path(destPath)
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

	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-errChan:
		return err
	}
}

func (a *s3adapter) Move(ctx context.Context, sourcePath string, destPath string) error {
	// RenameObject works only with directory buckets
	// It's not the platform agnostic
	if err := a.Copy(ctx, sourcePath, destPath); err != nil {
		return err
	} else if err := a.Delete(ctx, sourcePath, false); err != nil {
		return err
	}

	return nil
}

func (a *s3adapter) ComputeChecksum(ctx context.Context, path string, hash hash.Hash) (string, error) {
	hashChan := make(chan string, 1)
	errChan := make(chan error, 1)

	s3Key, versionId, err := validateAndParseS3Path(path)
	if err != nil {
		return "", err
	}

	go func() {
		defer close(hashChan)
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
		hashChan <- hex.EncodeToString(hash.Sum(nil))
	}()

	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case err := <-errChan:
		return "", err
	case v := <-hashChan:
		return v, nil
	}
}

func (s *s3adapter) Visibility(ctx context.Context, path string) (VisibilityMode, error) {
	errChan := make(chan error, 1)
	visChan := make(chan VisibilityMode, 1)

	s3Key, versionId, err := validateAndParseS3Path(path)
	if err != nil {
		return "", err
	}

	go func() {
		defer close(errChan)
		defer close(visChan)

		objAcl, err := s.client.GetObjectAcl(ctx, &s3.GetObjectAclInput{
			Bucket:    aws.String(s.bucketName),
			Key:       s3Key,
			VersionId: versionId,
		})
		if err != nil {
			errChan <- err
			return
		}

		for _, grant := range objAcl.Grants {
			if grant.Grantee != nil && grant.Grantee.URI != nil &&
				*grant.Grantee.URI == "http://acs.amazonaws.com/groups/global/AllUsers" &&
				grant.Permission == "READ" {
				visChan <- VisibilityPublic
				return
			}
		}

		visChan <- VisibilityPrivate
	}()

	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case err := <-errChan:
		return "", err
	case vis := <-visChan:
		return vis, nil
	}
}

func (a *s3adapter) SetVisibility(ctx context.Context, path string, visibility VisibilityMode) error {
	errChan := make(chan error, 1)

	objAcl, ok := a.visibilityToACL[visibility]
	if !ok {
		return errors.New("unsupported visibility mode")
	}

	s3Key, versionId, err := validateAndParseS3Path(path)
	if err != nil {
		return err
	}

	go func() {
		defer close(errChan)

		_, err := a.client.PutObjectAcl(ctx, &s3.PutObjectAclInput{
			Bucket:    aws.String(a.bucketName),
			Key:       s3Key,
			ACL:       objAcl,
			VersionId: versionId,
		})
		errChan <- err
	}()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-errChan:
		return err
	}
}

func (a *s3adapter) Exists(ctx context.Context, path string) (bool, error) {
	existsChan := make(chan bool, 1)
	errChan := make(chan error, 1)

	s3Key, versionId, err := validateAndParseS3Path(path)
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

	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case err := <-errChan:
		return false, err
	case exists := <-existsChan:
		return exists, nil
	}
}
