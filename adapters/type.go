package adapters

import (
	"context"
	"errors"
	"hash"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"time"

	"cloud.google.com/go/storage"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/jlaffaye/ftp"
)

var (
	ErrNilReader             = errors.New("read stream is required")
	ErrInvalidVisibilityMode = errors.New("invalid visibility mode")
)

// gofsxurl is a simple container that combines a parsed URL with
// associated HTTP headers. It is used to represent a resource
// location along with its metadata, such as custom request headers
// that may be needed when accessing the resource.
//
//goland:noinspection SpellCheckingInspection
type gofsxurl struct {
	url     *url.URL    // The parsed URL of the resource
	headers http.Header // HTTP headers associated with the resource
}

// VersionIdKey is a standard metadata key used to pass the version ID along with key.
// This is useful for adapters that support versioned files (e.g., S3, GCS, etc).
// Use this key to consistently reference version information across different backends.
const VersionIdKey = "gofsx-version-id"

// VisibilityMode represents the visibility level of a file or directory.
// It determines the accessibility of a resource (e.g., public vs private).
type VisibilityMode string

const (
	// VisibilityPublic means the file or directory is accessible to all users.
	VisibilityPublic VisibilityMode = "public"

	// VisibilityPrivate means the file or directory is restricted to authorised users only.
	VisibilityPrivate VisibilityMode = "private"
)

// Readable represents any storage backend that supports reading files.
// It is satisfied by any type that implements the Read method.
type Readable interface {
	// Read reads the contents of the file at the given path and returns it as a byte slice.
	Read(ctx context.Context, path string) ([]byte, error)

	// ReadStream opens the file at the given path and returns an io.ReadCloser for streaming reads.
	// This is intended for efficiently reading large files or when you want to process the file as a stream.
	// The caller is responsible for closing the returned reader to release any underlying resources (e.g., file descriptors).
	//
	// Parameters:
	//   - ctx: Context for cancellation and timeout control.
	//   - path: The path to the file to open for reading.
	//
	// Returns:
	//   - io.ReadCloser: A stream for reading the file contents. Must be closed by the caller.
	//   - error: Any error encountered while opening the file.
	ReadStream(ctx context.Context, path string) (io.ReadCloser, error)
}

// Writable represents any storage backend that supports writing files.
// TWriteConfig is the type of configuration used for writing (e.g., permissions, metadata).
type Writable[TWriteConfig any] interface {
	// Write writes content to the given path using the provided write configuration.
	// If the file already exists, its contents are replaced.
	Write(ctx context.Context, path string, content []byte, config *TWriteConfig) error

	// WriteStream writes data from the provided io.Reader stream to the given path.
	// This method is intended for efficiently handling large files or streaming uploads.
	// The implementation is responsible for reading from the stream and writing to the destination.
	//
	// Parameters:
	//   - ctx: Context for cancellation and timeout control.
	//   - path: The destination path to write the data to.
	//   - stream: The input stream to read data from.
	//   - config: Optional write configuration (e.g., permissions, metadata).
	//
	// Returns:
	//   - error: Any error encountered during the write operation.
	WriteStream(ctx context.Context, path string, stream io.Reader, config *TWriteConfig) error
}

// Deletable represents any storage backend that supports deleting files or directories.
// It is satisfied by any type that implements the Delete method.
type Deletable interface {
	// Delete removes the file or directory at the given path.
	// If recurse is true, directories are removed recursively.
	Delete(ctx context.Context, path string, recurse bool) error
}

// Movable represents any storage backend that supports both reading and deleting files.
// It is satisfied by any type that implements both Readable and Deletable.
type Movable interface {
	Readable
	Deletable
}

// Adapter defines a generic interface for interacting with a storage backend.
// It provides methods for file operations such as reading, writing, deleting,
// and metadata retrieval. Implementations may represent local filesystems,
// cloud storage providers, or other backends.
//
// Type parameters:
//   - TClient: the underlying storage client type (e.g., *s3.Client).
//   - TWriteConfig: configuration used when writing files (e.g., permissions).
//   - TPublicUrlConfig: configuration used when generating public URLs.
//   - TTemporaryUrlConfig: configuration used when generating signed/temporary URLs.
type Adapter[TClient any, TWriteConfig any, TPublicUrlConfig any, TTemporaryUrlConfig any] interface {
	Writable[TWriteConfig]
	Readable
	Deletable

	// GetPublicUrl returns a publicly accessible URL for the given path.
	// The URL may depend on the storage provider and configuration.
	GetPublicUrl(ctx context.Context, path string, config TPublicUrlConfig) (*url.URL, http.Header, error)

	// GetTemporaryUrl returns a signed, time-limited URL for the given path.
	// This is typically used to grant temporary access to a resource.
	GetTemporaryUrl(ctx context.Context, path string, config TTemporaryUrlConfig) (*url.URL, http.Header, error)

	// ListContents lists the contents of the directory at the given path.
	// If recurse is true, it performs a recursive listing of subdirectories.
	ListContents(ctx context.Context, path string, recurse bool) ([]string, error)

	// Copy duplicates the file from sourcePath to destPath within the same storage backend.
	Copy(ctx context.Context, sourcePath string, destPath string) error

	// Move renames or relocates a file from sourcePath to destPath.
	Move(ctx context.Context, sourcePath string, destPath string) error

	// Exists checks whether a file or directory exists at the given path.
	Exists(ctx context.Context, path string) (bool, error)

	// LastModified returns the last modification time of the file at the given path.
	LastModified(ctx context.Context, path string) (*time.Time, error)

	// MimeType returns the detected MIME type of the file at the given path.
	// Detection is performed using content sniffing where possible.
	MimeType(ctx context.Context, path string) (string, error)

	// Size returns the size of the file at the given path in bytes.
	Size(ctx context.Context, path string) (uint, error)

	// Visibility returns the visibility mode of the file or directory at the given path.
	// If the visibility cannot be determined, it returns an error.
	Visibility(ctx context.Context, path string) (VisibilityMode, error)

	// SetVisibility change the visibility mode of the file or directory at the given path.
	// If VisibilityMode can't be set, it returns an error.
	SetVisibility(ctx context.Context, path string, visibility VisibilityMode) error

	// ComputeChecksum computes a hash checksum of the file at the given path
	// using the provided hash.Hash (e.g., SHA-256, MD5).
	ComputeChecksum(ctx context.Context, path string, hasher hash.Hash) (string, error)

	// GetClient returns the underlying storage client instance used by the adapter.
	// The type depends on the backend implementation (e.g., *s3.Client for AWS S3).
	GetClient() *TClient
}

// LocalAdapter is a type alias for the generic Adapter interface specialized for local filesystem operations.
//
// - TClient: fs.FS (the Go filesystem interface)
// - TWriteConfig: LocalWriteOptions (options for writing files)
// - TPublicUrlConfig: any (not used for local adapter)
// - TTemporaryUrlConfig: any (not used for local adapter)
//
// Use LocalAdapter to interact with local filesystems using the unified Adapter API.
type LocalAdapter Adapter[fs.FS, LocalWriteOptions, any, any]

// S3Adapter is a type alias for the generic Adapter interface specialized for AWS S3 operations.
//
// - TClient: *s3.Client (AWS S3 client)
// - TWriteConfig: S3WriteConfig (options for writing files to S3)
// - TPublicUrlConfig: S3PublicUrlConfig (options for generating public URLs)
// - TTemporaryUrlConfig: any (not used for S3 adapter)
//
// Use S3Adapter to interact with AWS S3 buckets using the unified Adapter API.
type S3Adapter Adapter[s3.Client, S3WriteConfig, S3PublicUrlConfig, any]

// FTPAdapter is a type alias for the generic Adapter interface specialised for FTP operations.
//
// - TClient: *ftp.ServerConn (FTP client connection)
// - TWriteConfig: FTPWriteConfig (options for writing files over FTP)
// - TPublicUrlConfig: any (not applicable for FTP adapter)
// - TTemporaryUrlConfig: any (not applicable for FTP adapter)
//
// Use FTPAdapter to interact with remote FTP servers using the unified Adapter API.
type FTPAdapter Adapter[ftp.ServerConn, FTPWriteConfig, any, any]

// GCSAdapter is a type alias for the generic Adapter interface specialised for Google Cloud Storage (GCS) operations.
//
// - TClient: *storage.BucketHandle (GCS bucket handle client)
// - TWriteConfig: GCSWriteConfig (options for writing files to GCS)
// - TPublicUrlConfig: *storage.SignedURLOptions (options for generating signed URLs)
// - TTemporaryUrlConfig: any (not used for GCS adapter)
//
// Use GCSAdapter to interact with Google Cloud Storage buckets using the unified Adapter API.
type GCSAdapter Adapter[storage.BucketHandle, GCSWriteConfig, *storage.SignedURLOptions, any]
