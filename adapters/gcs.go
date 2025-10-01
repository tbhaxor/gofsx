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
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"cloud.google.com/go/storage"
	"github.com/gabriel-vasile/mimetype"
	"golang.org/x/oauth2/google"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"
)

//goland:noinspection SpellCheckingInspection
type gcsadapter struct {
	handle          *storage.BucketHandle
	visibilityToACL map[VisibilityMode]string
	aclToVisibility map[string]VisibilityMode
}

// GCSObjectRetainMode represents the retention mode for a Google Cloud Storage object.
// It controls whether the object is locked or unlocked for retention purposes.
type GCSObjectRetainMode string

const (
	// GCSObjectRetainLocked indicates the object is locked and cannot be deleted until the retention period expires.
	GCSObjectRetainLocked GCSObjectRetainMode = "Locked"
	// GCSObjectRetainUnlocked indicates the object is unlocked and can be deleted or modified.
	GCSObjectRetainUnlocked GCSObjectRetainMode = "Unlocked"
)

type GCSWriteConfig struct {
	// Visibility controls the ACL for the object (e.g., public or private).
	Visibility VisibilityMode
	// (Optional) RetainUntil provides the time until which the object is retained.
	RetainUntil *time.Time
	// RetentionMode specifies whether the object is locked or unlocked for retention.
	RetentionMode GCSObjectRetainMode
	// Metadata is arbitrary key-value metadata to associate with the object.
	Metadata map[string]string
}

// NewGCSAdapter initialises and returns a new GCSAdapter for interacting with a
// Google Cloud Storage bucket.
//
// It establishes a connection to the specified bucket using either the provided
// Google credentials or the default Application Default Credentials (ADC).
//
// Parameters:
//   - ctx: Context used to control cancellation and timeouts for API requests.
//   - credentials: Optional Google Cloud credentials. If nil, ADC will be used
//     (e.g., via GOOGLE_APPLICATION_CREDENTIALS or gcloud CLI authentication).
//   - bucketName: The name of the target GCS bucket.
//   - visibility: An optional mapping between internal VisibilityMode values
//     and GCS ACL strings (e.g., "private", "publicRead").
//
// Returns:
//   - GCSAdapter: An adapter wrapping the bucket handle with visibility/ACL
//     mappings.
//   - error: An error if the bucket cannot be accessed, the credentials are
//     invalid, or client initialisation fails.
//
// Default behaviour:
//   - If no visibility map is provided, the adapter uses a default mapping
//     between private/public visibility and GCS ACLs.
//   - Bucket existence is verified during initialisation via BucketHandle.Attrs.
func NewGCSAdapter(ctx context.Context, credentials *google.Credentials, bucketName string, visibility map[VisibilityMode]string) (GCSAdapter, error) {
	handleChan, errChan := makeValueErrChans[*storage.BucketHandle]()
	aclToVis := make(map[string]VisibilityMode)

	if visibility == nil {
		visibility = map[VisibilityMode]string{
			VisibilityPrivate: "private",
			VisibilityPublic:  "publicRead",
		}
		aclToVis = map[string]VisibilityMode{
			"private":    VisibilityPrivate,
			"publicRead": VisibilityPublic,
		}
	} else {
		for vis, acl := range visibility {
			aclToVis[acl] = vis
		}
	}
	go func() {
		defer close(handleChan)
		defer close(errChan)

		var client *storage.Client
		var err error

		if credentials != nil {
			client, err = storage.NewClient(ctx, option.WithCredentials(credentials))
		} else {
			client, err = storage.NewClient(ctx)
		}

		if err != nil {
			errChan <- err
			return
		}

		handle := client.Bucket(bucketName)
		if _, err := handle.Attrs(ctx); err != nil {
			errChan <- err
		} else {
			handleChan <- handle
		}

	}()

	handle, err := waitForValueOrErr(ctx, handleChan, errChan)
	if err != nil {
		return nil, err
	} else {
		return &gcsadapter{handle: handle, visibilityToACL: visibility, aclToVisibility: aclToVis}, nil
	}
}

func (a *gcsadapter) parsePath(path string) (*storage.ObjectHandle, error) {
	parsedUrl, err := url.Parse(path)
	if err != nil {
		return nil, err
	}
	parsedPath := strings.TrimLeft(strings.TrimSpace(parsedUrl.Path), "/")
	if len(parsedPath) == 0 {
		return nil, errors.New("path is required")
	}

	objHandle := a.handle.Object(parsedPath)
	if versionId := parsedUrl.Query().Get(VersionIdKey); len(versionId) == 0 {
		return objHandle, nil
	} else if parsedVersionId, err := strconv.ParseInt(versionId, 10, 64); err != nil {
		return nil, err
	} else {
		return objHandle.Generation(parsedVersionId), nil
	}
}

func (a *gcsadapter) ComputeChecksum(ctx context.Context, path string, hasher hash.Hash) (string, error) {
	if hasher == nil {
		hasher = md5.New()
	}
	csChan, errChan := makeValueErrChans[string]()

	go func() {
		defer close(csChan)
		defer close(errChan)

		reader, err := a.ReadStream(ctx, path)
		if err != nil {
			errChan <- err
			return
		}
		defer func(reader io.ReadCloser) {
			_ = reader.Close()
		}(reader)

		if _, err := io.Copy(hasher, reader); err != nil {
			errChan <- err
		} else {
			csChan <- hex.EncodeToString(hasher.Sum(nil))
		}
	}()

	return waitForValueOrErr(ctx, csChan, errChan)
}

func (a *gcsadapter) Copy(ctx context.Context, sourcePath string, destPath string) error {
	errChan := makeErrChan()

	go func() {
		defer close(errChan)
		_, err := a.handle.Object(destPath).CopierFrom(a.handle.Object(sourcePath)).Run(ctx)
		errChan <- err
	}()

	return waitForErr(ctx, errChan)
}

func (a *gcsadapter) Delete(ctx context.Context, path string, recurse bool) error {
	errChan := makeErrChan()
	objHandle, err := a.parsePath(path)
	if err != nil {
		return err
	}

	go func() {
		defer close(errChan)

		if !recurse {
			errChan <- objHandle.Delete(ctx)
		} else if keys, err := a.ListContents(context.Background(), objHandle.ObjectName(), true); err != nil {
			errChan <- err
		} else {
			wg := new(sync.WaitGroup)
			for _, key := range keys {
				wg.Add(1)

				// FIXME: Find elegant way to handle multiple errors, instead of single error.
				// For now, it ignores errors
				go func(key string, wg *sync.WaitGroup) {
					defer wg.Done()
					_ = a.handle.Object(key).Delete(ctx)
				}(key, wg)
			}
			wg.Wait()
		}
	}()

	return waitForErr(ctx, errChan)
}

func (a *gcsadapter) Exists(ctx context.Context, path string) (bool, error) {
	existsChan, errChan := makeValueErrChans[bool]()
	objHandle, err := a.parsePath(path)
	if err != nil {
		return false, err
	}

	go func() {
		defer close(existsChan)
		defer close(errChan)

		if _, err := objHandle.Attrs(ctx); err == nil {
			existsChan <- true
		} else if errors.Is(err, storage.ErrObjectNotExist) {
			existsChan <- false
		} else {
			errChan <- err
		}
	}()

	return waitForValueOrErr(ctx, existsChan, errChan)
}

func (a *gcsadapter) GetClient() *storage.BucketHandle {
	return a.handle
}

func (a *gcsadapter) GetPublicUrl(ctx context.Context, path string, config *storage.SignedURLOptions) (*url.URL, http.Header, error) {
	urlChan, errChan := makeValueErrChans[gofsxurl]()
	if config == nil {
		config = &storage.SignedURLOptions{}
	}
	if len(config.Method) == 0 {
		config.Method = http.MethodGet
	}
	if config.Expires.Second() == 0 {
		config.Expires = time.Now().Add(15 * time.Minute)
	}
	go func() {
		defer close(urlChan)
		defer close(errChan)

		if signedURL, err := a.handle.SignedURL(path, config); err != nil {
			errChan <- err
		} else if parsedUrl, err := url.Parse(signedURL); err != nil {
			errChan <- err
		} else {
			urlChan <- gofsxurl{url: parsedUrl}
		}
	}()

	if signedUrl, err := waitForValueOrErr(ctx, urlChan, errChan); err != nil {
		return nil, nil, err
	} else {
		return signedUrl.url, signedUrl.headers, nil
	}
}

func (a *gcsadapter) GetTemporaryUrl(_ context.Context, _ string, _ any) (*url.URL, http.Header, error) {
	return nil, nil, errors.ErrUnsupported
}

func (a *gcsadapter) LastModified(ctx context.Context, path string) (*time.Time, error) {
	modTimeChan, errChan := makeValueErrChans[*time.Time]()

	go func() {
		defer close(modTimeChan)
		defer close(errChan)

		if attrs, err := a.handle.Object(path).Attrs(ctx); err != nil {
			errChan <- err
		} else {
			modTimeChan <- &attrs.Updated
		}
	}()

	return waitForValueOrErr(ctx, modTimeChan, errChan)
}

func (a *gcsadapter) ListContents(ctx context.Context, path string, recurse bool) ([]string, error) {
	filesChan, errChan := makeValueErrChans[[]string]()

	if path == "." {
		path = ""
	}
	query := &storage.Query{
		Prefix: path,
	}
	if !recurse {
		query.Delimiter = "/"
	}

	go func() {
		defer close(filesChan)
		defer close(errChan)

		files := make([]string, 0)
		it := a.handle.Objects(ctx, query)
		for {
			attrs, err := it.Next()

			if errors.Is(err, iterator.Done) {
				break
			} else if err != nil {
				errChan <- err
			} else if attrs.Prefix != "" {
				// "Directory" prefix
				files = append(files, attrs.Prefix)
			} else {
				files = append(files, attrs.Name)
			}
		}

		filesChan <- files
	}()

	return waitForValueOrErr(ctx, filesChan, errChan)
}

func (a *gcsadapter) MimeType(ctx context.Context, path string) (string, error) {
	mimeTypeChan, errChan := makeValueErrChans[string]()
	objHandle, err := a.parsePath(path)
	if err != nil {
		return "", err
	}

	go func() {
		defer close(mimeTypeChan)
		defer close(errChan)

		if attrs, err := objHandle.Attrs(ctx); err != nil {
			errChan <- err
			return
		} else if len(attrs.ContentType) > 0 {
			mimeTypeChan <- attrs.ContentType
			return
		}

		reader, err := a.ReadStream(ctx, path)
		if err != nil {
			errChan <- err
			return
		}
		defer func(reader io.ReadCloser) {
			_ = reader.Close()
		}(reader)

		if mimeType, err := mimetype.DetectReader(reader); err != nil {
			errChan <- err
		} else {
			mimeTypeChan <- mimeType.String()
		}
	}()

	return waitForValueOrErr(ctx, mimeTypeChan, errChan)
}

func (a *gcsadapter) Move(ctx context.Context, sourcePath string, destPath string) error {
	errChan := makeErrChan()

	go func() {
		defer close(errChan)
		_, err := a.handle.Object(sourcePath).Move(ctx, storage.MoveObjectDestination{Object: destPath})
		errChan <- err
	}()

	return waitForErr(ctx, errChan)
}

func (a *gcsadapter) Read(ctx context.Context, path string) ([]byte, error) {
	reader, err := a.ReadStream(ctx, path)
	if err != nil {
		return nil, err
	}
	defer func(reader io.ReadCloser) {
		_ = reader.Close()
	}(reader)

	if content, err := io.ReadAll(reader); err != nil {
		return nil, err
	} else {
		return content, nil
	}
}

func (a *gcsadapter) ReadStream(ctx context.Context, path string) (io.ReadCloser, error) {
	readerChan, errChan := makeValueErrChans[io.ReadCloser]()
	objHandle, err := a.parsePath(path)
	if err != nil {
		return nil, err
	}

	go func() {
		defer close(readerChan)
		defer close(errChan)

		if reader, err := objHandle.NewReader(ctx); err != nil {
			errChan <- err
		} else {
			readerChan <- reader
		}
	}()

	return waitForValueOrErr(ctx, readerChan, errChan)
}

func (a *gcsadapter) SetVisibility(ctx context.Context, path string, visibility VisibilityMode) error {
	errChan := makeErrChan()
	objHandle, err := a.parsePath(path)
	if err != nil {
		return err
	}
	if !validateVisibilityMode(visibility) {
		return ErrInvalidVisibilityMode
	}
	go func() {
		defer close(errChan)

		_, err := objHandle.Update(ctx, storage.ObjectAttrsToUpdate{
			PredefinedACL: a.visibilityToACL[visibility],
		})
		errChan <- err
	}()

	return waitForErr(ctx, errChan)
}

func (a *gcsadapter) Size(ctx context.Context, path string) (uint, error) {
	sizeChan, errChan := makeValueErrChans[uint]()
	objHandle, err := a.parsePath(path)
	if err != nil {
		return uint(0), err
	}

	go func() {
		defer close(sizeChan)
		defer close(errChan)

		if attrs, err := objHandle.Attrs(ctx); err != nil {
			errChan <- err
		} else {
			sizeChan <- uint(attrs.Size)
		}
	}()

	return waitForValueOrErr(ctx, sizeChan, errChan)
}

func (a *gcsadapter) Visibility(ctx context.Context, path string) (VisibilityMode, error) {
	visChan, errChan := makeValueErrChans[VisibilityMode]()
	objHandle, err := a.parsePath(path)
	if err != nil {
		return "", err
	}

	go func() {
		defer close(visChan)
		defer close(errChan)

		if attrs, err := objHandle.Attrs(ctx); err != nil {
			errChan <- err
		} else {
			for _, acl := range attrs.ACL {
				if acl.Entity == storage.AllUsers {
					visChan <- VisibilityPublic
					return
				}
			}

			visChan <- VisibilityPrivate
		}
	}()

	return waitForValueOrErr(ctx, visChan, errChan)
}

func (a *gcsadapter) Write(ctx context.Context, path string, content []byte, config *GCSWriteConfig) error {
	return a.WriteStream(ctx, path, bytes.NewBuffer(content), config)
}

func (a *gcsadapter) WriteStream(ctx context.Context, path string, stream io.Reader, config *GCSWriteConfig) error {
	if stream == nil {
		return ErrNilReader
	}
	var objRetention *storage.ObjectRetention
	if config == nil {
		config = &GCSWriteConfig{}
	}
	if config.Visibility == "" {
		config.Visibility = VisibilityPrivate
	} else if !validateVisibilityMode(config.Visibility) {
		return ErrInvalidVisibilityMode
	}
	if config.RetainUntil == nil {
		config.RetentionMode = ""
	} else {
		objRetention = &storage.ObjectRetention{
			RetainUntil: *config.RetainUntil,
		}

		switch config.RetentionMode {
		case GCSObjectRetainLocked, GCSObjectRetainUnlocked:
			objRetention.Mode = string(config.RetentionMode)
		default:
			return fmt.Errorf("invalid retention mode %s", config.RetentionMode)
		}
	}

	errChan := makeErrChan()

	go func() {
		defer close(errChan)

		writer := a.handle.Object(path).NewWriter(ctx)
		if _, err := io.Copy(writer, stream); err != nil {
			errChan <- err
			return
		}

		if err := writer.Close(); err != nil {
			errChan <- err
			return
		}

		_, err := a.handle.Object(path).
			Update(ctx, storage.ObjectAttrsToUpdate{
				PredefinedACL: a.visibilityToACL[config.Visibility],
				Retention:     objRetention,
				Metadata:      config.Metadata,
			})

		errChan <- err
	}()

	return waitForErr(ctx, errChan)
}
